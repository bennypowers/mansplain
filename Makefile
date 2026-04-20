.PHONY: build test lint install clean

build:
	go build -o dist/mansplain .

test:
	go test ./... -count=1

lint:
	golangci-lint run ./...

install: build
	cp dist/mansplain ~/.local/bin/mansplain

clean:
	rm -rf dist/
