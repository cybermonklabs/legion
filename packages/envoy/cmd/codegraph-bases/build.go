package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/builder"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

func runBuild(ctx context.Context, args []string, out, diag io.Writer) error {
	return runBuildWithTerminationLog(ctx, args, out, diag, "/dev/termination-log")
}

func runBuildWithTerminationLog(ctx context.Context, args []string, out, diag io.Writer, terminationLog string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		choices := []string{"render"}
		for _, kind := range jobspec.Kinds() {
			choices = append(choices, string(kind))
		}
		_, err := fmt.Fprintf(out, "Usage: codegraph-bases build {%s} [options]\n", strings.Join(choices, "|"))
		return err
	}
	if args[0] == "render" {
		return renderBuild(args[1:], out, diag)
	}
	if args[0] == "resolve-source" {
		return runSourceResolution(ctx, args[1:], out)
	}
	kind := jobspec.Kind(args[0])
	flags := flag.NewFlagSet("codegraph-bases build "+args[0], flag.ContinueOnError)
	flags.SetOutput(diag)
	input := flags.String("request", "", "builder request as JSON or a path to a JSON file")
	testBuckets, productionBuckets := buildBucketFlags(flags)
	measurements := flags.Bool("measurements", false, "record builder measurements in verified test buckets")
	requiredDisk := flags.Int64("required-disk-bytes", 0, "minimum free bytes on the builder scratch filesystem")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	_, request, err := readBuildRequest(*input, kind)
	if err != nil {
		return err
	}
	if err := applyBuildBucketFlags(&request, *testBuckets, *productionBuckets); err != nil {
		return err
	}
	request.MeasureCompression = request.MeasureCompression || *measurements
	if *requiredDisk < 0 {
		return errors.New("--required-disk-bytes cannot be negative")
	}
	request.RequiredDiskBytes = *requiredDisk
	err = builder.Execute(ctx, kind, request, diag)
	var refusal *builder.TestBucketRoleRefusal
	if errors.As(err, &refusal) {
		if writeErr := os.WriteFile(terminationLog, []byte(strings.TrimSpace(refusal.Error())+"\n"), 0600); writeErr != nil {
			return errors.Join(err, fmt.Errorf("write termination message: %w", writeErr))
		}
	}
	return err
}

func runSourceResolution(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 1 && len(args) != 2 {
		return errors.New("source lookup requires a repository ID and, if known, a full commit")
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return errors.New("source lookup requires a numeric repository ID")
	}
	var commit string
	if len(args) == 2 {
		commit = args[1]
	}
	return builder.ResolveSourceInBroker(ctx, id, commit, out)
}

func renderBuild(args []string, out, diag io.Writer) error {
	flags := flag.NewFlagSet("codegraph-bases build render", flag.ContinueOnError)
	flags.SetOutput(diag)
	var opts jobspec.Options
	kind := flags.String("kind", "", "builder kind")
	input := flags.String("request", "", "builder request as JSON or a path to a JSON file")
	diskProfile := flags.String("disk-profile", "", "path to the measured disk profile for this Job")
	testBuckets, productionBuckets := buildBucketFlags(flags)
	flags.StringVar(&opts.Name, "job-name", "", "exact Job name for scheduler submissions")
	flags.StringVar(&opts.GenerateName, "generate-name", "", "Job name prefix for session submissions")
	flags.StringVar(&opts.Namespace, "namespace", "", "Job namespace")
	flags.StringVar(&opts.Image, "image", "", "builder image reference")
	flags.StringVar(&opts.ServiceAccount, "service-account", "", "Kubernetes ServiceAccount in the namespace")
	flags.StringVar(&opts.Queue, "queue", "", "build queue name")
	flags.StringVar(&opts.SpotClass, "spot-class", "", "spot compute class for short Jobs and updates")
	flags.StringVar(&opts.OnDemandClass, "on-demand-class", "", "on-demand compute class for full builds")
	flags.StringVar(&opts.ComputeClass, "compute-class", "", "compute class override for a fetch probe")
	flags.StringVar(&opts.WorkerCluster, "worker", "", "MultiKueue worker cluster for a fetch probe")
	flags.StringVar(&opts.WorkerCluster, "worker-cluster", "", "alias for --worker")
	flags.StringVar(&opts.Chain, "chain", "", "chain label value for Job adoption")
	flags.StringVar(&opts.SessionID, "session-id", "", "submitting session identifier")
	flags.StringVar(&opts.SessionTitle, "session-title", "", "submitting session title")
	flags.StringVar(&opts.Fault, "fault", "", "fault passed to a Job that uses verified test buckets")
	flags.StringVar(&opts.BrokerEgressLabel, "broker-egress-label", "", "pod label key that admits the configured broker connection")
	flags.BoolVar(&opts.Measurements, "measurements", false, "measure builds that use verified test buckets")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	opts.Kind = jobspec.Kind(*kind)
	body, request, err := readBuildRequest(*input, opts.Kind)
	if err != nil {
		return err
	}
	if err := applyBuildBucketFlags(&request, *testBuckets, *productionBuckets); err != nil {
		return err
	}
	if *testBuckets != "" || *productionBuckets != "" {
		body, err = json.Marshal(request)
		if err != nil {
			return err
		}
	}
	opts.Attempt, opts.Request = request.Attempt, body
	if opts.Kind == jobspec.FetchProbe && opts.SpotClass == "" {
		opts.SpotClass = "build-nosandbox-spot"
	}
	if err := request.Validate(opts.Kind); err != nil {
		return err
	}
	if err := readDiskProfile(*diskProfile, &opts.DiskProfile); err != nil {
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

func readDiskProfile(path string, profile *jobspec.DiskProfile) error {
	if path == "" {
		return errors.New("--disk-profile is required")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(profile); err != nil {
		return fmt.Errorf("decode disk profile: %w", err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("disk profile must contain exactly one JSON object")
	}
	return nil
}

func buildBucketFlags(flags *flag.FlagSet) (*string, *string) {
	return flags.String("test-buckets", "", "configured regional test bucket pair"),
		flags.String("production-buckets", "", "configured regional production bucket pair")
}

func applyBuildBucketFlags(request *builder.Request, test, production string) error {
	for _, input := range []struct {
		flag, value string
		pair        *codegraphbases.BucketPair
	}{
		{"--test-buckets", test, &request.TestBuckets},
		{"--production-buckets", production, &request.ProductionBuckets},
	} {
		if input.value == "" {
			continue
		}
		pair, err := codegraphbases.ParseBucketPair(input.value)
		if err != nil {
			return fmt.Errorf("%s: %w", input.flag, err)
		}
		if len(*input.pair) != 0 && !maps.Equal(pair, *input.pair) {
			return fmt.Errorf("%s disagrees with the builder request", input.flag)
		}
		*input.pair = pair
	}
	return nil
}

func readBuildRequest(input string, kind jobspec.Kind) (json.RawMessage, builder.Request, error) {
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
	if kind == jobspec.List {
		if err := jobspec.ValidateListRequestIdentity(data); err != nil {
			return nil, builder.Request{}, err
		}
	}
	return data, request, nil
}
