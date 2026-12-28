// Command backupstores migrates the stores eventstore's backup test starts from and writes them to
// -out as one tar archive (eventstoretest.Build, eventstoretest.Archive).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/infra/eventstore/eventstoretest"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "backupstores:", err)
		os.Exit(1)
	}
}

func run() error {
	clickhouse := flag.String("clickhouse", "", "the ClickHouse binary")
	out := flag.String("out", "", "the tar archive this writes")
	flag.Parse()
	if *clickhouse == "" || *out == "" {
		return errors.New("-clickhouse and -out are required")
	}
	binary, err := filepath.Abs(*clickhouse)
	if err != nil {
		return err
	}
	root, err := os.MkdirTemp("", "backupstores")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(root) }()
	if _, err := eventstoretest.Build(context.Background(), binary, root, true); err != nil {
		return err
	}
	file, err := os.Create(*out)
	if err != nil {
		return err
	}
	if err := eventstoretest.Archive(root, file); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
