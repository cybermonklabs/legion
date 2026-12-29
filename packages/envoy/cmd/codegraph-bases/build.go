package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/codegraphbases/builder"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

func runBuild(ctx context.Context, args []string, out, diag io.Writer) error {
	return runBuildWithTerminationLog(ctx, args, out, diag, "/dev/termination-log")
}

func runBuildWithTerminationLog(ctx context.Context, args []string, out, diag io.Writer, terminationLog string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(out, "Usage: codegraph-bases build {render|update|full|list|withdraw|bucket-gc|retire|fetch-probe} [options]")
		return err
	}
	if args[0] == "render" {
		return renderBuild(args[1:], out, diag)
	}
	kind := jobspec.Kind(args[0])
	flags := flag.NewFlagSet("codegraph-bases build "+args[0], flag.ContinueOnError)
	flags.SetOutput(diag)
	input := flags.String("request", "", "builder request as JSON or a path to a JSON file")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	_, request, err := readBuildRequest(*input)
	if err != nil {
		return err
	}
	err = builder.Execute(ctx, kind, request, diag)
	var refusal *builder.TestBucketRoleRefusal
	if errors.As(err, &refusal) {
		if writeErr := os.WriteFile(terminationLog, []byte(strings.TrimSpace(refusal.Error())+"\n"), 0600); writeErr != nil {
			return errors.Join(err, fmt.Errorf("write termination message: %w", writeErr))
		}
	}
	return err
}

func renderBuild(args []string, out, diag io.Writer) error {
	flags := flag.NewFlagSet("codegraph-bases build render", flag.ContinueOnError)
	flags.SetOutput(diag)
	var opts jobspec.Options
	kind := flags.String("kind", "", "builder kind")
	input := flags.String("request", "", "builder request as JSON or a path to a JSON file")
	flags.StringVar(&opts.Name, "job-name", "", "exact Job name for scheduler submissions")
	flags.StringVar(&opts.GenerateName, "generate-name", "", "Job name prefix for session submissions")
	flags.StringVar(&opts.Namespace, "namespace", "", "Job namespace")
	flags.StringVar(&opts.Image, "image", "", "builder image reference")
	flags.StringVar(&opts.ServiceAccount, "service-account", "", "Kubernetes ServiceAccount in the namespace")
	flags.StringVar(&opts.Queue, "queue", "", "build queue name")
	flags.StringVar(&opts.SpotClass, "spot-class", "", "spot compute class for short Jobs and updates")
	flags.StringVar(&opts.OnDemandClass, "on-demand-class", "", "on-demand compute class for full builds")
	flags.StringVar(&opts.ComputeClass, "compute-class", "", "compute class override for a fetch probe")
	flags.StringVar(&opts.WorkerCluster, "worker-cluster", "", "MultiKueue worker cluster for a fetch probe")
	flags.StringVar(&opts.Chain, "chain", "", "chain label value for Job adoption")
	flags.StringVar(&opts.SessionID, "session-id", "", "submitting session identifier")
	flags.StringVar(&opts.SessionTitle, "session-title", "", "submitting session title")
	flags.StringVar(&opts.Fault, "fault", "", "fault passed to a Job that uses verified test buckets")
	flags.StringVar(&opts.BrokerEgressLabel, "broker-egress-label", "", "pod label key that admits the configured broker connection")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	body, request, err := readBuildRequest(*input)
	if err != nil {
		return err
	}
	opts.Kind, opts.Attempt, opts.Request = jobspec.Kind(*kind), request.Attempt, body
	if err := request.Validate(opts.Kind); err != nil {
		return err
	}
	job, err := jobspec.Render(opts)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(job)
}

func readBuildRequest(input string) (json.RawMessage, builder.Request, error) {
	if input == "" {
		return nil, builder.Request{}, errors.New("--request is required")
	}
	data := []byte(input)
	if !strings.HasPrefix(strings.TrimSpace(input), "{") {
		var err error
		data, err = os.ReadFile(input)
		if err != nil {
			return nil, builder.Request{}, err
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var request builder.Request
	if err := dec.Decode(&request); err != nil {
		return nil, builder.Request{}, fmt.Errorf("decode builder request: %w", err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, builder.Request{}, errors.New("builder request must hold exactly one JSON object")
	}
	return data, request, nil
}
