// Command rteffect runs one routine of this previous daemon against the database at RT_DSN, inside
// one transaction that it rolls back: under the project's tree keys (mode fenced), as the daemon takes
// them, or without them (mode plain). Scratch for the INFRA-10310 red team; not part of any release.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/projectrows"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Println("EFFECT usage: rteffect fenced|plain PROJECT")
		os.Exit(2)
	}
	mode, project := os.Args[1], os.Args[2]
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Getenv("RT_DSN"))
	if err != nil {
		fmt.Println("EFFECT connect:", err)
		os.Exit(2)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		fmt.Println("EFFECT begin:", err)
		os.Exit(2)
	}
	defer tx.Rollback(ctx)
	if mode == "fenced" {
		var roots []string
		if err := tx.QueryRow(ctx, "select legion_take_trees($1, '{}'::text[], '{}'::text[], $2::text[], '{}'::text[], '{}'::int[], '{}'::text[])",
			project, []string{project + "-1"}).Scan(&roots); err != nil {
			fmt.Println("EFFECT take trees:", err)
			os.Exit(2)
		}
		var fence string
		if err := tx.QueryRow(ctx, "select coalesce(current_setting('legion.fence', true), '')").Scan(&fence); err != nil {
			fmt.Println("EFFECT read fence:", err)
			os.Exit(2)
		}
		fmt.Printf("EFFECT %s: holds tree keys %v, legion.fence=%q\n", mode, roots, fence)
	}
	result, err := projectrows.Rename(ctx, tx, project, "NEW")
	fmt.Printf("EFFECT %s: projectrows.Rename(%s) wrote %v, error: %v\n", mode, project, result, err)
	if err != nil {
		os.Exit(1)
	}
}
