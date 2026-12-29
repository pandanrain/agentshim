.PHONY: build test vet fmt clean

build:
	@mkdir -p bin
	@go build -trimpath -o bin/agentshim ./cmd/agentshim

test:
	@go vet ./...
	@go test -race -count=1 ./...

fmt:
	@gofmt -w .

clean:
	@rm -rf bin coverage.out
