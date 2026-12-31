// Package sweep runs the store's sweep statement, which it keeps zlib-compressed.
package sweep

import (
	"bytes"
	"compress/zlib"
	"context"
	_ "embed"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
)

//go:embed sweep.sql.zz
var compressed []byte

// Statement returns the sweep statement.
func Statement() (string, error) {
	reader, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return "", err
	}
	defer reader.Close()
	text, err := io.ReadAll(reader)
	return string(text), err
}

// Run deletes the rows of project that the sweep statement names and returns how many it deleted.
// The caller holds the project's tree keys.
func Run(ctx context.Context, tx pgx.Tx, project string) (int64, error) {
	statement, err := Statement()
	if err != nil {
		return 0, fmt.Errorf("read the sweep statement: %w", err)
	}
	tag, err := tx.Exec(ctx, statement, project)
	if err != nil {
		return 0, fmt.Errorf("sweep %s: %w", project, err)
	}
	return tag.RowsAffected(), nil
}
