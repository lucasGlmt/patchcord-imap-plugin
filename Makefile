.PHONY: deps build pack install-local

PLUGIN_ID := fr.glmtsolutions.patchcord-imap-plugin
PLUGIN_VERSION := 0.1.0
PLATFORM ?= $(shell go env GOOS)-$(shell go env GOARCH)
BINARY := binaries/$(PLATFORM)/plugin
PACKAGE := $(PLUGIN_ID)-$(PLUGIN_VERSION).patchcord-plugin

deps:
	go mod tidy

build: deps
	mkdir -p $(dir $(BINARY))
	go build -o $(BINARY) .

pack: build
	patchcord plugin pack . -o $(PACKAGE)

install-local: pack
	patchcord plugin install $(PACKAGE)
