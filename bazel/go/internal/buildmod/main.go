package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/mod/modfile"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || len(args)%2 != 0 {
		return errors.New("usage: buildmod SOURCE DESTINATION [SOURCE DESTINATION ...]")
	}
	for i := 0; i < len(args); i += 2 {
		if err := writeBuildMod(args[i], args[i+1]); err != nil {
			return err
		}
	}
	return nil
}

func writeBuildMod(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	file, err := modfile.Parse(src, data, nil)
	if err != nil {
		return err
	}
	normalizeRequires(file)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, modfile.Format(file.Syntax), 0o644)
}

func normalizeRequires(file *modfile.File) {
	file.Syntax.Stmt = slices.DeleteFunc(file.Syntax.Stmt, func(stmt modfile.Expr) bool {
		switch stmt := stmt.(type) {
		case *modfile.Line:
			return stmt.Token[0] == "require"
		case *modfile.LineBlock:
			return stmt.Token[0] == "require"
		default:
			return false
		}
	})
	if len(file.Require) == 0 {
		return
	}

	slices.SortFunc(file.Require, func(a, b *modfile.Require) int {
		return cmp.Or(cmp.Compare(a.Mod.Path, b.Mod.Path), cmp.Compare(a.Mod.Version, b.Mod.Version))
	})
	block := &modfile.LineBlock{
		Token: []string{"require"},
		Line:  make([]*modfile.Line, 0, len(file.Require)),
	}
	for _, req := range file.Require {
		line := req.Syntax
		if !line.InBlock {
			line.Token = line.Token[1:]
			line.InBlock = true
		}
		line.Comments = modfile.Comments{}
		block.Line = append(block.Line, line)
	}
	file.Syntax.Stmt = append(file.Syntax.Stmt, block)
}
