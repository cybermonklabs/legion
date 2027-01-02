// Command going-eval writes the command bar's evaluation seed into a migrated Dispatch database,
// runs the evaluation's questions against a Dispatch server that holds it, and runs the whole
// evaluation against a server binary.
//
// Usage:
//
//	go run ./cmd/going-eval seed --database-url <url>
//	go run ./cmd/going-eval answers --server <url> [--person <email>] [--tasks <ids>] [--parallel <n>] [--timeout <duration>] [--out <dir>]
//	go run ./cmd/going-eval answers --from <answers.jsonl> [--tasks <ids>] [--out <dir>]
//	go run ./cmd/going-eval lines --out <tries.jsonl> [--sets dev,seen] [--tries 3] [--parallel 6] [--extra <questions.json>]
//	go run ./cmd/going-eval run --database-url <url> --server-bin <path> --out <dir> [--tasks <ids or kinds>] [--tries <n>] [--parallel <n>] [--models real|fake] [--chat-tokens-per-minute <n>] [--control all-ask|unapproved-message]
//	go run ./cmd/going-eval calibrate [--out <dir>]
//
// The seed is the one in going/eval. A database that holds other projects is refused.
// The answers run starts one command-bar run for each question, as the person the question names,
// reads its event stream until it ends, and checks the answer with code: the words each fact needs
// and the words it must not hold (checks.json), the links it must give, the rows of each chart or
// table, and no row of a drawn table or chart written again in the words. checks.json also names
// the words of a task whose own words count from a date that is past. With --from, it checks the
// answers of an earlier run again, and asks no server. The lines run reads the command bar's first
// line of each case in lines.json with the typed decision model, as the line route does, and
// counts the right lines, the wrong File lines and the time by set and kind.
//
// The run tries each task of tasks.json --tries times, each try on a copy of the seeded database
// with a server of its own. The person reads the line the server puts on top and starts the run on
// it; when the first search hit is on top, the person takes the Ask row the bar shows above the
// hits, since the bar offers no Do row there. The person approves or rejects each plan as the task
// says, and reads the answer. A change task passes by
// the end state of the database, with no change the task did not ask for; a question passes by
// its end state, its links and chart rows, and a judge model that reads each fact in the answer.
// The chat models spend at most 500,000 tokens a minute. Each try's record is a file under --out,
// and a run started again on the same --out runs only the tries that have no result. The run
// exits 1 when a floor of going/eval/floors.go is missed. A task class the server cannot do yet
// is reported as not on this build. calibrate measures the judge alone against labels.json.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/going/eval"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "going-eval: name a command: seed, answers, lines, run or calibrate")
		return 2
	}
	var err error
	switch args[0] {
	case "seed":
		err = seed(ctx, args[1:], stdout)
	case "answers":
		err = answers(ctx, args[1:], stdout)
	case "lines":
		err = lines(ctx, args[1:], stdout)
	case "run":
		err = runCommand(ctx, args[1:], stdout)
	case "calibrate":
		err = calibrateCommand(ctx, args[1:], stdout)
	default:
		err = fmt.Errorf("unknown command %q: the commands are seed, answers, lines, run and calibrate", args[0])
	}
	if err != nil {
		fmt.Fprintln(stderr, "going-eval:", err)
		return 1
	}
	return 0
}

func seed(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("seed", flag.ContinueOnError)
	databaseURL := flags.String("database-url", "", "the migrated Dispatch database to seed")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *databaseURL == "" {
		return errors.New("seed needs --database-url")
	}
	loaded, err := eval.LoadSeed(eval.Files)
	if err != nil {
		return err
	}
	database, err := store.Open(ctx, *databaseURL)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return err
	}
	if err := eval.RefuseOtherProjects(ctx, database, loaded); err != nil {
		return err
	}
	wrote, err := eval.WriteSeed(ctx, database, loaded)
	if err != nil {
		return err
	}
	if wrote {
		fmt.Fprintln(stdout, "going-eval: wrote the seed")
	} else {
		fmt.Fprintln(stdout, "going-eval: the database holds the seed already")
	}
	return nil
}
