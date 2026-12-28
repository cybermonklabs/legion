package main

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: buildtemplate clock | <postgres-socket-directory>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(arg string) error {
	if arg != "clock" {
		return testpg.BuildBazelTemplate(arg)
	}
	all, err := migrations.All()
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return fmt.Errorf("the daemon snapshot has no migrations")
	}
	newest := all[len(all)-1]
	at, err := time.Parse("20060102150405", strconv.Itoa(newest.Version))
	if err != nil {
		return fmt.Errorf("read the time in the newest daemon migration %s: %w", newest.Name, err)
	}
	_, err = fmt.Println(at.Unix())
	return err
}
