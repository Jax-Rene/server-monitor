.PHONY: fmt vet test build-linux clean deploy

BIN := build/server-monitor-linux-amd64

fmt:
	gofmt -w .

vet:
	go vet ./...

test:
	go test -v ./...

build-linux:
	mkdir -p build
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="-s -w" -o $(BIN) .

clean:
	rm -rf build

deploy:
	@if [ -z "$(HOST)" ]; then echo "Usage: make deploy HOST=user@your-server"; exit 1; fi
	bash deploy/deploy.sh "$(HOST)"
