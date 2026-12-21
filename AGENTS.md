# geese

A Go library that runs schema migrations for services that run as many
processes on one PostgreSQL database, while they serve. README.md explains
what it does, PROTOCOL.md how its processes speak to each other, and
`docs/decisions/` why it works as it does.

## Checking a change

CI (`.github/workflows/ci.yml`) runs these, and each must pass:

```bash
test -z "$(gofmt -l .)"
go vet ./... && go vet -tags integration ./...
go test ./...
go test -tags integration ./...   # against PostgreSQL in Docker
go mod tidy -diff
```

A change to the protocol must stay safe to roll out
(PROTOCOL.md, "Changing the protocol").

## Commits

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/):
`fix:` and `feat:` for changes to what geese does, `feat!:` for a breaking
change to its Go API or protocol, and `chore:`, `ci:`, `docs:` or `test:`
for the rest. A dependency update that changes no code is `chore(deps):`.
