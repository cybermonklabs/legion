package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/infra/provider"
)

var version = "0.0.0-dev"

func main() {
	if err := errors.Join(run(), natschart.Close()); err != nil {
		fmt.Fprintf(os.Stderr, "envoy-infra: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	prov, err := provider.Plugin()
	if err != nil {
		return err
	}
	return prov.Run(context.Background(), "envoy-infra", version)
}
