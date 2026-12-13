package main

import (
	"context"
	"os"

	"github.com/sjawhar/envoy/infra/buckets"
)

func main() {
	os.Exit(buckets.Command(context.Background(), append([]string{"initialize"}, os.Args[1:]...), os.Stdout, os.Stderr))
}
