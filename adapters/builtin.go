package adapters

import "github.com/pandanrain/agentshim"

// Builtin returns all built-in CLI adapters supported out of the box.
func Builtin() []agentshim.Adapter {
	return []agentshim.Adapter{
		ClaudeAdapter{},
		CodexAdapter{},
		GeminiAdapter{},
		AntigravityAdapter{},
		CodeBuddyAdapter{},
		DeepSeekAdapter{},
	}
}

// BuiltinReservedIDs returns all canonical IDs and aliases used by Builtin adapters.
func BuiltinReservedIDs() []string {
	var ids []string
	for _, a := range Builtin() {
		ids = append(ids, a.ID())
		ids = append(ids, a.Aliases()...)
	}
	return ids
}
