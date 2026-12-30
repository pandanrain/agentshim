package adapters

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pandanrain/agentshim"
)

var (
	validModelIDRe          = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]*$`)
	multiSpaceSepRe         = regexp.MustCompile(`\s{2,}`)
	antigravityEffortTailRe = regexp.MustCompile(`^(.*)-(low|medium|high|xhigh|max)$`)
	antigravityLabelEffRe   = regexp.MustCompile(`(?i)^(.*?)\s*\((low|medium|high|xhigh|max)\)\s*$`)
	codebuddyHelpModelsRe   = regexp.MustCompile(`Currently supported:\s*\(([^)]+)\)`)
)

var canonicalEffortOrder = []string{"low", "medium", "high", "xhigh", "max", "ultra"}

func orderEfforts(efforts map[string]bool) []string {
	var ordered []string
	for _, level := range canonicalEffortOrder {
		if efforts[level] {
			ordered = append(ordered, level)
		}
	}
	var extra []string
	for level := range efforts {
		found := false
		for _, known := range canonicalEffortOrder {
			if known == level {
				found = true
				break
			}
		}
		if !found && level != "" {
			extra = append(extra, level)
		}
	}
	sort.Strings(extra)
	return append(ordered, extra...)
}

// --- Antigravity (`agy models`) ---

func probeAntigravityModels(ctx context.Context, bin string) ([]agentshim.ModelOption, string) {
	if bin == "" {
		return nil, ""
	}
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, "models")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, ""
	}
	models := parseAntigravityModels(string(out))
	if len(models) == 0 {
		return nil, ""
	}
	return models, models[0].Value
}

func parseAntigravityModels(output string) []agentshim.ModelOption {
	type rawEntry struct {
		id    string
		label string
	}
	var entries []rawEntry
	for _, rawLine := range strings.Split(output, "\n") {
		if idx := strings.LastIndex(rawLine, "\r"); idx >= 0 {
			rawLine = rawLine[idx+1:]
		}
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		var id, label string
		if parts := strings.Split(line, "\t"); len(parts) == 2 {
			id = strings.TrimSpace(parts[0])
			label = strings.TrimSpace(parts[1])
		} else if !strings.Contains(line, "\t") {
			if sep := multiSpaceSepRe.Split(line, 2); len(sep) == 2 {
				id = strings.TrimSpace(sep[0])
				label = strings.TrimSpace(sep[1])
			}
		}
		if id == "" || label == "" || !validModelIDRe.MatchString(id) {
			continue
		}
		entries = append(entries, rawEntry{id: id, label: label})
	}
	if len(entries) == 0 {
		return nil
	}

	type groupedModel struct {
		baseID      string
		baseLabel   string
		firstRawID  string
		firstLabel  string
		firstEffort string
		efforts     map[string]bool
		standalone  bool
	}
	var order []string
	groups := make(map[string]*groupedModel)

	for _, e := range entries {
		lowerID := strings.ToLower(e.id)
		idMatch := antigravityEffortTailRe.FindStringSubmatch(lowerID)
		labelMatch := antigravityLabelEffRe.FindStringSubmatch(e.label)

		if len(idMatch) == 3 && len(labelMatch) == 3 && strings.EqualFold(idMatch[2], labelMatch[2]) && !strings.Contains(lowerID, "orchestrator") {
			effort := strings.ToLower(idMatch[2])
			baseID := e.id[:len(e.id)-len(effort)-1]
			baseLabel := strings.TrimSpace(labelMatch[1])
			key := "group:" + strings.ToLower(baseID)
			g, exists := groups[key]
			if !exists {
				g = &groupedModel{
					baseID:      baseID,
					baseLabel:   baseLabel,
					firstRawID:  e.id,
					firstLabel:  e.label,
					firstEffort: effort,
					efforts:     map[string]bool{},
				}
				groups[key] = g
				order = append(order, key)
			}
			g.efforts[effort] = true
			continue
		}

		key := "exact:" + lowerID
		if _, exists := groups[key]; !exists {
			groups[key] = &groupedModel{
				baseID:     e.id,
				baseLabel:  e.label,
				firstRawID: e.id,
				firstLabel: e.label,
				standalone: true,
			}
			order = append(order, key)
		}
	}

	result := make([]agentshim.ModelOption, 0, len(order))
	for _, key := range order {
		g := groups[key]
		if g.standalone || len(g.efforts) <= 1 {
			result = append(result, agentshim.ModelOption{
				Label:      g.firstLabel,
				Value:      g.firstRawID,
				EffortMode: "none",
			})
			continue
		}
		efforts := orderEfforts(g.efforts)
		defaultEffort := g.firstEffort
		if g.efforts["high"] {
			defaultEffort = "high"
		} else if defaultEffort == "" && len(efforts) > 0 {
			defaultEffort = efforts[0]
		}
		result = append(result, agentshim.ModelOption{
			Label:         g.baseLabel,
			Value:         g.baseID,
			Efforts:       efforts,
			DefaultEffort: defaultEffort,
			EffortMode:    "suffix",
		})
	}
	return result
}

// --- Codex (`$CODEX_HOME/models_cache.json` + `config.toml`) ---

func codexHomeDir() string {
	if h := strings.TrimSpace(os.Getenv("CODEX_HOME")); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".codex")
}

func probeCodexModelsFromDisk() ([]agentshim.ModelOption, string) {
	codexHome := codexHomeDir()
	if codexHome == "" {
		return nil, ""
	}
	defaultModel := ""
	if cfgRaw, err := os.ReadFile(filepath.Join(codexHome, "config.toml")); err == nil {
		for _, line := range strings.Split(string(cfgRaw), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if strings.HasPrefix(trimmed, "[") {
				break
			}
			if !strings.Contains(trimmed, "=") {
				continue
			}
			k, v, ok := strings.Cut(trimmed, "=")
			if !ok {
				continue
			}
			if strings.TrimSpace(k) == "model" {
				v = strings.TrimSpace(v)
				if idx := strings.Index(v, "#"); idx >= 0 {
					v = strings.TrimSpace(v[:idx])
				}
				defaultModel = strings.Trim(v, `"'`)
				break
			}
		}
	}

	data, err := os.ReadFile(filepath.Join(codexHome, "models_cache.json"))
	if err != nil {
		return nil, defaultModel
	}
	models := parseCodexModelsCache(data)
	if len(models) > 0 && defaultModel == "" {
		defaultModel = models[0].Value
	}
	return models, defaultModel
}

func parseCodexModelsCache(data []byte) []agentshim.ModelOption {
	var cache struct {
		Models []struct {
			Slug                    string `json:"slug"`
			ID                      string `json:"id"`
			DisplayName             string `json:"display_name"`
			Description             string `json:"description"`
			Visibility              string `json:"visibility"`
			DefaultReasoningLevel   string `json:"default_reasoning_level"`
			SupportedReasoningLevel []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil
	}
	var res []agentshim.ModelOption
	seen := map[string]bool{}
	for _, m := range cache.Models {
		if strings.EqualFold(strings.TrimSpace(m.Visibility), "hide") {
			continue
		}
		id := strings.TrimSpace(m.Slug)
		if id == "" {
			id = strings.TrimSpace(m.ID)
		}
		if id == "" || seen[strings.ToLower(id)] {
			continue
		}
		seen[strings.ToLower(id)] = true
		label := strings.TrimSpace(m.DisplayName)
		if label == "" {
			label = id
		}
		effortSet := map[string]bool{}
		for _, lvl := range m.SupportedReasoningLevel {
			if e := strings.ToLower(strings.TrimSpace(lvl.Effort)); e != "" {
				effortSet[e] = true
			}
		}
		efforts := orderEfforts(effortSet)
		effortMode := "none"
		defaultEffort := ""
		if len(efforts) > 0 {
			effortMode = "flag"
			defaultEffort = strings.ToLower(strings.TrimSpace(m.DefaultReasoningLevel))
			if defaultEffort == "" || !effortSet[defaultEffort] {
				if effortSet["high"] {
					defaultEffort = "high"
				} else {
					defaultEffort = efforts[0]
				}
			}
		}
		res = append(res, agentshim.ModelOption{
			Label:         label,
			Value:         id,
			Description:   strings.TrimSpace(m.Description),
			Efforts:       efforts,
			DefaultEffort: defaultEffort,
			EffortMode:    effortMode,
		})
	}
	return res
}

// --- CodeBuddy (`~/.codebuddy/local_storage/*.info` + `--help` fallback) ---

func codeBuddyHomeDir() string {
	if h := strings.TrimSpace(os.Getenv("CODEBUDDY_HOME")); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".codebuddy")
}

func probeCodeBuddyModels(ctx context.Context, bin string) ([]agentshim.ModelOption, string) {
	if models := readCodeBuddyStorageModels(); len(models) > 0 {
		return models, models[0].Value
	}
	if bin == "" {
		return nil, ""
	}
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, "--help")
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return nil, ""
	}
	models := parseCodeBuddyHelpModels(string(out))
	if len(models) == 0 {
		return nil, ""
	}
	return models, models[0].Value
}

func readCodeBuddyStorageModels() []agentshim.ModelOption {
	cbHome := codeBuddyHomeDir()
	if cbHome == "" {
		return nil
	}
	storageDir := filepath.Join(cbHome, "local_storage")
	entries, err := os.ReadDir(storageDir)
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".info") {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.Size() == 0 || info.Size() > 2<<20 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(storageDir, entry.Name()))
		if err != nil {
			continue
		}
		if models := parseCodeBuddyStorageJSON(data); len(models) > 0 {
			return models
		}
	}
	return nil
}

func parseCodeBuddyStorageJSON(data []byte) []agentshim.ModelOption {
	type cbModelMeta struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
		Description string `json:"description"`
	}
	type cbDataPayload struct {
		Agents []struct {
			Description string   `json:"description"`
			Models      []string `json:"models"`
		} `json:"agents"`
		Models []cbModelMeta `json:"models"`
	}
	type cbRecord struct {
		Data cbDataPayload `json:"data"`
	}

	var payload cbDataPayload
	var records []cbRecord
	if err := json.Unmarshal(data, &records); err == nil && len(records) > 0 {
		for _, rec := range records {
			if len(rec.Data.Models) > 0 || len(rec.Data.Agents) > 0 {
				payload = rec.Data
				break
			}
		}
	} else {
		var single cbRecord
		if err := json.Unmarshal(data, &single); err == nil {
			payload = single.Data
		}
	}

	if len(payload.Models) == 0 && len(payload.Agents) == 0 {
		return nil
	}

	metaByID := make(map[string]cbModelMeta, len(payload.Models))
	for _, m := range payload.Models {
		if id := strings.TrimSpace(m.ID); id != "" {
			metaByID[id] = m
		}
	}

	var orderedIDs []string
	for _, ag := range payload.Agents {
		if strings.EqualFold(strings.TrimSpace(ag.Description), "cli agent") && len(ag.Models) > 0 {
			orderedIDs = ag.Models
			break
		}
	}
	if len(orderedIDs) == 0 {
		for _, ag := range payload.Agents {
			if len(ag.Models) > 0 {
				orderedIDs = ag.Models
				break
			}
		}
	}
	if len(orderedIDs) == 0 {
		for _, m := range payload.Models {
			if id := strings.TrimSpace(m.ID); id != "" {
				orderedIDs = append(orderedIDs, id)
			}
		}
	}

	nameCounts := map[string]int{}
	resolvedLabel := func(id string) string {
		if m, ok := metaByID[id]; ok {
			if dn := strings.TrimSpace(m.DisplayName); dn != "" {
				return dn
			}
			if n := strings.TrimSpace(m.Name); n != "" {
				return n
			}
		}
		return id
	}
	seenID := map[string]bool{}
	var uniqueIDs []string
	for _, raw := range orderedIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seenID[id] {
			continue
		}
		seenID[id] = true
		uniqueIDs = append(uniqueIDs, id)
		nameCounts[strings.ToLower(resolvedLabel(id))]++
	}

	res := make([]agentshim.ModelOption, 0, len(uniqueIDs))
	for _, id := range uniqueIDs {
		label := resolvedLabel(id)
		if nameCounts[strings.ToLower(label)] > 1 {
			if strings.HasSuffix(strings.ToLower(id), "-free") {
				label += " (Free)"
			} else {
				label = label + " (" + id + ")"
			}
		}
		res = append(res, agentshim.ModelOption{
			Label:       label,
			Value:       id,
			Description: strings.TrimSpace(metaByID[id].Description),
			EffortMode:  "none",
		})
	}
	return res
}

func parseCodeBuddyHelpModels(helpText string) []agentshim.ModelOption {
	m := codebuddyHelpModelsRe.FindStringSubmatch(helpText)
	if len(m) < 2 {
		return nil
	}
	parts := strings.Split(m[1], ",")
	var res []agentshim.ModelOption
	seen := map[string]bool{}
	for _, p := range parts {
		id := strings.TrimSpace(p)
		if id == "" || !validModelIDRe.MatchString(id) || seen[id] {
			continue
		}
		seen[id] = true
		res = append(res, agentshim.ModelOption{
			Label:      id,
			Value:      id,
			EffortMode: "none",
		})
	}
	return res
}

// --- DeepSeek Harness (`dsh --profile headless --dump-config`) ---

func probeDeepSeekModels(ctx context.Context, bin string) ([]agentshim.ModelOption, string) {
	if bin == "" {
		return nil, ""
	}
	runCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, "--profile", "headless", "--dump-config")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, ""
	}
	models := parseDeepSeekDumpConfigModels(string(out))
	if len(models) == 0 {
		return nil, ""
	}
	return models, models[0].Value
}

func parseDeepSeekDumpConfigModels(configYAML string) []agentshim.ModelOption {
	lines := strings.Split(configYAML, "\n")
	inDefaultModelBlock := false
	var modelID, provider string
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "- id:") {
			if inDefaultModelBlock && modelID != "" {
				break
			}
			inDefaultModelBlock = strings.Contains(trimmed, "agent-default-model")
			continue
		}
		if !inDefaultModelBlock {
			continue
		}
		if strings.HasPrefix(trimmed, "model:") {
			modelID = strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "model:")), `"'`)
		} else if strings.HasPrefix(trimmed, "provider:") {
			provider = strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "provider:")), `"'`)
		}
	}
	if modelID == "" {
		return nil
	}
	desc := "DeepSeek Harness"
	if provider != "" {
		desc = "DeepSeek Harness (" + provider + ")"
	}
	return []agentshim.ModelOption{
		{
			Label:       formatDeepSeekModelLabel(modelID),
			Value:       modelID,
			Description: desc,
			EffortMode:  "none",
		},
	}
}

func formatDeepSeekModelLabel(id string) string {
	parts := strings.Split(strings.TrimSpace(id), "-")
	for i, p := range parts {
		if p == "" {
			continue
		}
		switch strings.ToLower(p) {
		case "deepseek":
			parts[i] = "DeepSeek"
		case "flash":
			parts[i] = "Flash"
		case "pro":
			parts[i] = "Pro"
		case "chat":
			parts[i] = "Chat"
		case "reasoner":
			parts[i] = "Reasoner"
		default:
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

// --- Static fallbacks for CLIs without a live model list subcommand ---

func defaultClaudeModels() []agentshim.ModelOption {
	return []agentshim.ModelOption{
		{Label: "Claude Sonnet 4.6", Value: "claude-sonnet-4-6", EffortMode: "none"},
		{Label: "Claude Opus 4.6", Value: "claude-opus-4-6", EffortMode: "none"},
		{Label: "Claude Haiku 4.5", Value: "claude-haiku-4-5", EffortMode: "none"},
	}
}

func defaultGeminiModels() []agentshim.ModelOption {
	return []agentshim.ModelOption{
		{Label: "Gemini 2.5 Pro", Value: "gemini-2.5-pro", EffortMode: "none"},
		{Label: "Gemini 2.5 Flash", Value: "gemini-2.5-flash", EffortMode: "none"},
	}
}
