package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/atefake"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/preview"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const defaultAddr = "127.0.0.1:8543"

var ctlOps = []string{"create", "get", "suspend", "resume", "revert", "delete", "crash", "drain", "terminate"}

var usage = "usage: legion-atefake serve --listen ADDR --state DIR [--config FILE] | ctl " + strings.Join(ctlOps, "|") + " [flags]"

var errPreviewNotCreate = errors.New("--preview applies to create only")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "serve":
			return serve(ctx, args[1:], out, errOut)
		case "ctl":
			return ctl(ctx, args[1:], out, errOut)
		case "-h", "--help":
			fmt.Fprintln(out, usage)
			return nil
		}
	}
	return errors.New(usage)
}

func loopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if host == "localhost" || net.ParseIP(host).IsLoopback() {
		return nil
	}
	return errors.New("use a loopback address: the local fake has no authentication")
}

func loadConfig(path string) (atefake.Config, error) {
	if path == "" {
		return atefake.Config{Templates: map[string]atefake.Template{"local": {Command: []string{"sleep", "2147483647"}}}}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return atefake.Config{}, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var cfg atefake.Config
	if err := dec.Decode(&cfg); err != nil {
		return atefake.Config{}, fmt.Errorf("read config: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return atefake.Config{}, errors.New("config must contain one JSON object")
	}
	return cfg, nil
}

func serve(ctx context.Context, args []string, out, errOut io.Writer) (err error) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(errOut)
	addr := fs.String("listen", defaultAddr, "loopback address to listen on")
	state := fs.String("state", "", "directory for local actor files")
	config := fs.String("config", "", "JSON template and worker configuration")
	budget := fs.Duration("termination-budget", 0, "actor shutdown grace period (default 30m)")
	timeout := fs.Duration("process-timeout", 0, "limit on each freeze, thaw or exit after kill of an actor's processes (default 1m)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("serve takes only flags")
	}
	if err := loopback(*addr); err != nil {
		return err
	}
	cfg, err := loadConfig(*config)
	if err != nil {
		return err
	}
	cfg.StateDir, cfg.TerminationBudget, cfg.ProcessTimeout = *state, *budget, *timeout
	s, err := atefake.New(cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	defer l.Close()
	g := grpc.NewServer()
	s.Register(g)
	if _, err := fmt.Fprintln(out, l.Addr()); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, g.Stop)
	defer stop()
	if err := g.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}

func ctl(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	op := args[0]
	switch {
	case op == "-h" || op == "--help":
		fmt.Fprintln(out, usage)
		return nil
	case !slices.Contains(ctlOps, op):
		return fmt.Errorf("unknown ctl operation %q", op)
	}
	fs := flag.NewFlagSet("ctl "+op, flag.ContinueOnError)
	fs.SetOutput(errOut)
	addr := fs.String("addr", defaultAddr, "fake server address")
	space := fs.String("atespace", "local", "actor atespace")
	name := fs.String("actor", "", "actor name")
	uid := fs.String("uid", "", "expected actor UID (reads the current UID if omitted)")
	template := fs.String("template", "local", "template name for create")
	optIn := fs.Bool("preview", false, "send the "+preview.Header+" header with create, which a create from a template with an external volume needs")
	worker := fs.String("worker", "local", "worker name for drain or terminate")
	deadline := fs.Duration("timeout", 10*time.Second, "RPC deadline")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	workerOp := op == "drain" || op == "terminate"
	if fs.NArg() != 0 || !workerOp && *name == "" {
		return errors.New("actor operations require --actor NAME; worker operations use --worker NAME")
	}
	if *optIn && op != "create" {
		return errPreviewNotCreate
	}
	if err := loopback(*addr); err != nil {
		return err
	}
	conn, err := grpc.NewClient(*addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, *deadline)
	defer cancel()
	c := ateapi.NewControlClient(conn)
	ref := &ateapi.ObjectRef{Atespace: *space, Name: *name}
	if *uid == "" && !workerOp && op != "create" && op != "get" {
		a, err := c.GetActor(ctx, &ateapi.GetActorRequest{Actor: ref})
		if err != nil {
			return err
		}
		*uid = a.GetMetadata().GetUid()
	}
	var result proto.Message
	switch op {
	case "create":
		if *optIn {
			ctx = metadata.AppendToOutgoingContext(ctx, preview.Header, "true")
		}
		result, err = c.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{Metadata: &ateapi.ResourceMetadata{Atespace: *space, Name: *name}, ActorTemplate: &ateapi.ObjectRef{Atespace: *space, Name: *template}}})
	case "get":
		result, err = c.GetActor(ctx, &ateapi.GetActorRequest{Actor: ref})
	case "suspend":
		r, e := c.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: ref, Options: &ateapi.SuspendOptions{Uid: *uid, Mode: ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS}})
		result, err = r.GetActor(), e
	case "resume":
		r, e := c.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: ref, Options: &ateapi.ResumeActorRequest_Options{Uid: *uid}})
		result, err = r.GetActor(), e
	case "revert":
		r, e := c.RevertActor(ctx, &ateapi.RevertActorRequest{Actor: ref, Options: &ateapi.RevertActorRequest_Options{Uid: *uid}})
		result, err = r.GetActor(), e
	case "delete":
		result, err = c.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: ref, Options: &ateapi.DeleteOptions{Uid: *uid}})
	case "crash":
		result, err = atefake.CrashRemote(ctx, conn, ref, *uid)
	case "drain":
		r, e := c.DrainWorker(ctx, &ateapi.DrainWorkerRequest{Worker: &ateapi.ObjectRef{Name: *worker}})
		result, err = r.GetWorker(), e
	case "terminate":
		result, err = atefake.TerminateWorkerRemote(ctx, conn, *worker)
	}
	if err != nil {
		return err
	}
	b, err := protojson.MarshalOptions{Multiline: true, Indent: "  "}.Marshal(result)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(b))
	return err
}
