package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/lag"
	"github.com/sjawhar/envoy/internal/codegraphbases/testguard"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		_, _ = fmt.Fprintln(os.Stderr, err)
		switch {
		case errors.Is(err, codegraphbases.ErrDiskLow):
			os.Exit(4)
		case errors.Is(err, codegraphbases.ErrBaseMissing):
			os.Exit(3)
		default:
			os.Exit(1)
		}
	}
}

type commandOptions struct {
	buckets, store, checkout, repo, engine, generation string
	image, envFile, list, engineStore, withdraw        string
	engineRow                                          string
	testBuckets, productionBuckets                     string
	print, test                                        bool
	enqueueOnly, basesOnly                             bool
	skipGC                                             bool
	view                                               string
	nativeCheckout                                     string
	nativeRootFD                                       int
	watch                                              time.Duration
}

func parse(command string, args []string, diag io.Writer) (commandOptions, error) {
	var o commandOptions
	flags := flag.NewFlagSet("codegraph-bases "+command, flag.ContinueOnError)
	flags.SetOutput(diag)
	switch command {
	case "sources":
		flags.BoolVar(&o.print, "print", false, "print the source list")
	case "prepare":
		flags.StringVar(&o.checkout, "checkout", "", "checkout directory")
		flags.BoolVar(&o.skipGC, "skip-gc", false, "leave collection to the pod's collector and retirement owner")
	case "retire-index":
		flags.StringVar(&o.checkout, "checkout", "", "checkout directory")
		flags.BoolVar(&o.enqueueOnly, "enqueue-only", false, "queue the discovered legacy indexes for the supervised retirement owner")
	case "retirement-owner":
		flags.StringVar(&o.view, "view", "", "stable name of this pod checkout mount view")
		flags.StringVar(&o.nativeCheckout, "native-checkout", "", "authorized native checkout path")
		flags.IntVar(&o.nativeRootFD, "native-root-fd", -1, "inherited directory descriptor for the authorized native checkout")
	case "gc":
		flags.BoolVar(&o.basesOnly, "bases-only", false, "collect unused shared bases without processing checkout retirement")
	case "marks", "guard":
	case "ready":
		flags.StringVar(&o.image, "image", "", "consumer image digest")
		flags.StringVar(&o.envFile, "env-file", "", "consumer environment file")
	case "lag":
		flags.DurationVar(&o.watch, "watch", 0, "repeat at this interval")
	case "fetch":
		flags.StringVar(&o.generation, "generation", "", "generation UUID")
	case "publish":
		flags.StringVar(&o.generation, "generation", "", "sealed generation UUID")
		flags.StringVar(&o.engineStore, "engine-store", "", "sealed generation's engine directory")
		flags.StringVar(&o.engineRow, "engine-row", "", "JSON engine hash, archive release and settings for the sealed generation")
		flags.StringVar(&o.withdraw, "withdraw", "", "generation UUID to withdraw")
		flags.StringVar(&o.list, "list", "", `source list JSON file with "test": true`)
	default:
		return o, fmt.Errorf("unknown command %q", command)
	}
	if command != "retire-index" && command != "retirement-owner" {
		flags.StringVar(&o.buckets, "buckets", os.Getenv("CODEGRAPH_BASES_BUCKETS"), "regional bucket pair")
	}
	if command == "prepare" || command == "marks" || command == "gc" || command == "retire-index" ||
		command == "retirement-owner" || command == "fetch" {
		flags.StringVar(&o.store, "store", "", "consumer store root")
	}
	if command == "lag" || command == "fetch" || command == "publish" {
		flags.StringVar(&o.repo, "repo", "", "normalized forge repository")
		flags.StringVar(&o.engine, "engine", "", "engine hash")
	}
	if command == "publish" || command == "fetch" || command == "guard" {
		flags.BoolVar(&o.test, "test", false, "use test buckets only")
		flags.StringVar(&o.testBuckets, "test-buckets", "", "configured test bucket pair")
		flags.StringVar(&o.productionBuckets, "production-buckets", "", "configured production bucket pair")
	}
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	if flags.NArg() != 0 {
		return o, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	return o, nil
}

func run(ctx context.Context, args []string, out, diag io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		_, _ = fmt.Fprintln(out, "Usage: codegraph-bases {sources|prepare|gc|marks|ready|retire-index|retirement-owner|lag|guard|publish|fetch} [options]")
		return nil
	}
	command := args[0]
	o, err := parse(command, args[1:], diag)
	if err != nil {
		return err
	}
	if err := o.validate(command); err != nil {
		return err
	}
	if command == "sources" || command == "marks" {
		refreshCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		ctx = refreshCtx
	}
	root := o.store
	if root == "" && os.Getenv("CODEGRAPH_SHARED_CONFIG") != "" {
		root = filepath.Dir(os.Getenv("CODEGRAPH_SHARED_CONFIG"))
	}
	if command == "prepare" || command == "gc" || command == "marks" || command == "retire-index" ||
		command == "retirement-owner" || command == "fetch" || (command == "sources" && !o.print) {
		if !filepath.IsAbs(root) {
			return errors.New("an absolute consumer store root is required")
		}
		root = filepath.Clean(root)
		if filepath.Base(root) == "shared.json" || codegraphbases.ValidEngineHash(filepath.Base(root)) {
			return errors.New("--store must name the directory containing shared.json")
		}
	}
	consumer := codegraphbases.Consumer{Root: root, Log: diag}
	if command == "retire-index" {
		if o.enqueueOnly {
			return consumer.QueueRetirement(ctx, o.checkout)
		}
		return consumer.RetireIndex(ctx, o.checkout)
	}
	if command == "retirement-owner" {
		if o.nativeRootFD == -1 {
			return consumer.RunRetirementOwner(ctx, o.view, nil)
		}
		root := os.NewFile(uintptr(o.nativeRootFD), o.nativeCheckout)
		if root == nil {
			return errors.New("--native-root-fd is not an open descriptor")
		}
		syscall.CloseOnExec(o.nativeRootFD)
		defer root.Close()
		return consumer.RunRetirementOwner(ctx, o.view, &codegraphbases.NativeRetirementCheckout{Path: o.nativeCheckout, Root: root})
	}
	if command == "gc" {
		engine, err := consumer.Engine(ctx)
		if err != nil {
			return err
		}
		if o.basesOnly {
			return consumer.CollectBases(ctx, engine.Hash)
		}
		return consumer.GC(ctx, engine.Hash)
	}
	buckets, err := codegraphbases.ParseBucketPair(o.buckets)
	if err != nil {
		return err
	}
	guarded := o.test || command == "guard"
	if guarded {
		test, err := codegraphbases.ParseBucketPair(o.testBuckets)
		if err != nil {
			return fmt.Errorf("--test-buckets: %w", err)
		}
		production, err := codegraphbases.ParseBucketPair(o.productionBuckets)
		if err != nil {
			return fmt.Errorf("--production-buckets: %w", err)
		}
		if err := testguard.ValidateTargets(buckets, test, production); err != nil {
			return err
		}
	}
	client, err := codegraphbases.NewClient(ctx)
	if err != nil {
		return err
	}
	defer client.Close()
	consumer.Buckets = buckets
	consumer.Objects = codegraphbases.Store{Client: client}
	if guarded {
		if err := testguard.VerifyMarkers(ctx, client, buckets); err != nil {
			return err
		}
	}
	if command == "guard" {
		return nil
	}
	return o.execute(ctx, command, consumer, out)
}

func (o commandOptions) validate(command string) error {
	if (command == "prepare" || command == "retire-index") && o.checkout == "" {
		return errors.New("--checkout is required")
	}
	if command == "retirement-owner" && o.view == "" {
		return errors.New("--view is required")
	}
	if command == "retirement-owner" && (o.nativeCheckout != "" || o.nativeRootFD != -1) &&
		(!filepath.IsAbs(o.nativeCheckout) || filepath.Clean(o.nativeCheckout) != o.nativeCheckout || o.nativeRootFD < 3) {
		return errors.New("native retirement requires a clean absolute --native-checkout and an inherited --native-root-fd")
	}
	if command == "ready" && (o.image == "" || o.envFile == "") {
		return errors.New("--image and --env-file are required")
	}
	if command == "lag" || command == "fetch" {
		if !codegraphbases.ValidRepo(o.repo) || !codegraphbases.ValidEngineHash(o.engine) {
			return errors.New("a normalized --repo and a 64-hex --engine are required")
		}
	}
	if command == "fetch" && !codegraphbases.ValidGeneration(o.generation) {
		return errors.New("--generation must be a UUID")
	}
	if (command == "publish" || command == "fetch") && !o.test {
		return errors.New("--test is required")
	}
	if command == "publish" {
		switch {
		case o.list != "" && o.generation == "" && o.withdraw == "" && o.engineStore == "" && o.engineRow == "":
		case o.withdraw != "" && o.generation == "" && o.list == "" && o.engineStore == "" && o.engineRow == "" && codegraphbases.ValidGeneration(o.withdraw):
		case o.generation != "" && o.engineStore != "" && o.list == "" && o.withdraw == "" && codegraphbases.ValidGeneration(o.generation):
			if _, err := codegraphbases.FixtureEngineRoot(o.engineStore); err != nil {
				return err
			}
		default:
			return errors.New("choose one of --list, --withdraw, or --engine-store with --generation")
		}
	}
	if o.watch < 0 {
		return errors.New("--watch must be a positive interval")
	}
	return nil
}

func (o commandOptions) execute(ctx context.Context, command string, consumer codegraphbases.Consumer, out io.Writer) error {
	jsonOut := json.NewEncoder(out)
	switch command {
	case "sources":
		sources, err := consumer.Sources(ctx, o.print)
		if err == nil && o.print {
			err = jsonOut.Encode(struct {
				codegraphbases.Sources
				Buckets codegraphbases.BucketPair `json:"buckets"`
			}{Sources: sources, Buckets: consumer.Buckets})
		}
		return err
	case "prepare":
		prepare := consumer.Prepare
		if o.skipGC {
			prepare = consumer.PrepareForSupervisedWarmup
		}
		result, err := prepare(ctx, o.checkout)
		if err != nil {
			return err
		}
		return jsonOut.Encode(result)
	case "marks":
		return consumer.Marks(ctx)
	case "ready":
		engine, err := codegraphbases.ImageEngine(ctx, o.image, o.envFile)
		if err != nil {
			return err
		}
		return codegraphbases.Ready(ctx, consumer.Objects, consumer.Buckets, engine, newLagClient(), out)
	case "lag":
		return reportLag(ctx, consumer, o.repo, o.engine, o.watch, out)
	case "publish":
		return o.publish(ctx, consumer, out)
	case "fetch":
		result, err := consumer.Fetch(ctx, o.repo, o.engine, o.generation)
		if err != nil {
			return fmt.Errorf("test fetch: %v", err)
		}
		return jsonOut.Encode(result)
	default:
		return fmt.Errorf("unknown command %q", command)
	}
}

func newLagClient() *lag.Client {
	token := os.Getenv("GH_TOKEN")
	if token == "" {
		token = os.Getenv("GITHUB_TOKEN")
	}
	return lag.NewClient(token)
}
