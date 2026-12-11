# Run `make help` to list targets. CI calls these targets so that local runs
# and CI runs execute the same commands.

GO ?= go

# Extra flags for `go test`. Verbose by default; override with e.g.
# `make test TESTFLAGS=` or `make test TESTFLAGS='-v -run TestFoo -count=1'`.
TESTFLAGS ?= -v

COVERPROFILE ?= cover.out

# gotestsum runs `go test` and also writes a JUnit XML report, which CI uploads
# to Codecov Test Analytics. It runs through `go run` at a pinned version so the
# nix jobs and the setup-go jobs need no extra install step.
GOTESTSUM ?= $(GO) run gotest.tools/gotestsum@v1.13.0
JUNITFILE ?= junit.xml

# Modules in this repository. The examples module has its own go.mod.
MODULES := . examples

.DEFAULT_GOAL := help

# Fail if the working tree has any uncommitted change, including new untracked
# files, which `git diff --exit-code` misses. The *-check targets run a
# generator and then call this, so they need a clean tree to start from.
define check-clean
	@if [ -n "$$(git status --porcelain)" ]; then \
		echo "error: $(1) left uncommitted changes:"; \
		git status --short; \
		git --no-pager diff; \
		exit 1; \
	fi
endef

.PHONY: help
help: ## List targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-14s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.PHONY: all
all: check build test ## Run every check, build, and test

.PHONY: build
build: ## Build the library and the examples
	@for m in $(MODULES); do echo "==> go build $$m"; $(GO) build -C $$m ./... || exit 1; done

.PHONY: test
# -coverpkg credits coverage to every package in the module, not just the
# package under test. Without it, the online tests in internal/integration_tests
# would add nothing to the coverage of the root ngrok package they exercise.
# It names the module path rather than ./... because .envrc puts GOPATH, and so
# the module cache, under .direnv/ in this directory, and ./... would match
# every dependency in that cache.
COVERPKG ?= golang.ngrok.com/ngrok/v2/...

test: ## Run tests with the race detector; write coverage and JUnit reports
	$(GOTESTSUM) --junitfile=$(JUNITFILE) --format=standard-verbose -- \
		-race -covermode=atomic -coverpkg=$(COVERPKG) -coverprofile=$(COVERPROFILE) $(TESTFLAGS) ./...
	@$(GO) tool cover -func=$(COVERPROFILE) | tail -n 1

.PHONY: coverage
coverage: test ## Run tests, then open the coverage report in a browser
	$(GO) tool cover -html=$(COVERPROFILE)

.PHONY: check
check: tidy-check fix-check fmt-check lint proto-check ## Run every non-test check

.PHONY: tidy
tidy: ## Run go mod tidy in every module
	@for m in $(MODULES); do echo "==> go mod tidy $$m"; $(GO) mod tidy -C $$m || exit 1; done

.PHONY: tidy-check
tidy-check: tidy ## Fail if go.mod or go.sum are not tidy
	$(call check-clean,go mod tidy)

.PHONY: fix
fix: ## Apply go fix modernizations in every module
	@for m in $(MODULES); do echo "==> go fix $$m"; $(GO) fix -C $$m ./... || exit 1; done

.PHONY: fix-check
fix-check: ## Fail if go fix would change any file (run `make fix` to apply)
	@for m in $(MODULES); do echo "==> go fix -diff $$m"; $(GO) fix -C $$m -diff ./... || exit 1; done

.PHONY: fmt
fmt: ## Format code with goimports
	$(GO) install golang.org/x/tools/cmd/goimports@v0.3.0
	goimports -format-only -w -local golang.ngrok.com *.go examples

.PHONY: fmt-check
fmt-check: fmt ## Fail if formatting changes any file
	$(call check-clean,goimports)

.PHONY: lint
lint: ## Run golangci-lint
	golangci-lint run --enable=bodyclose .

.PHONY: gen-proto
gen-proto: ## Regenerate protobuf code
	protoc --go_out=. --go_opt=module=golang.ngrok.com/ngrok/v2 ./internal/pb/middleware.proto

.PHONY: proto-check
proto-check: gen-proto ## Fail if generated protobuf code is out of date
	$(call check-clean,gen-proto)

.PHONY: docs
docs: ## Serve package docs locally with pkgsite
	pkill pkgsite || true
	pkgsite >/dev/null 2>&1 & \
		xdg-open http://127.0.0.1:8080/golang.ngrok.com/ngrok/v2
