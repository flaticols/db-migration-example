.PHONY: build test tidy up legacy-up goose-up goose-status goose-down

build:
	go build ./...

test:
	go test ./internal/migrate/... -v -count=1

tidy:
	go mod tidy

# Local CLI helpers. Set DATABASE_URL first.
up:
	go run ./cmd/migrate up

legacy-up:
	go run ./cmd/migrate legacy-up

goose-up:
	go run ./cmd/migrate goose-up

goose-status:
	go run ./cmd/migrate goose-status

goose-down:
	go run ./cmd/migrate goose-down-to 0
