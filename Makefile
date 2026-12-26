BINARY := bin/kubectl-why
VERSION ?= dev

.PHONY: build test lint clean

build:
	go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(BINARY) ./cmd/kubectl-why

test:
	go test ./...

lint:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "run gofmt -w ."; exit 1; }
	go vet ./...

clean:
	rm -rf bin
