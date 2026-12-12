package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"
)

const usageText = `usage: envoy-infra routes record --namespace <ns> --statefulset <name> --out <file> [--context <kubeconfig context>] [--kubectl <path>] [--route-port <port>]
       envoy-infra routes check --namespace <ns> --statefulset <name> --record <file> [--context <kubeconfig context>] [--kubectl <path>] [--monitor-port <port>] [--route-port <port>]
  record, once routeAuthorization's env stage has rolled every pod, before routes, run as the person
    who deploys, through a kubeconfig context that holds the cluster's CA (gcloud container clusters
    get-credentials without --dns-endpoint; a context with no CA records none, and the Job's check
    then exits 2): saves each pod's uid and its nats container's restart count and start, and the
    context and server of the cluster it read and the digest of each of its CA certificates
    ("in-cluster" in a pod with no kubeconfig and no --context, which reads the cluster as the
    pod's ServiceAccount); exit 0 when recorded, 2 otherwise, and while any pod's route port
    already requires authorization. A record is valid only for a secretKey that has never been under
    authorization: after a rollback below authorization, or any exit 1 of check, rotate to a new
    secretKey first.
  check, once authorization is on every pod, run as the operator's Job, of the record's cluster:
    one CA certificate shared, or, when either side holds none, its context and server; exit 0
    when authorization is in force with a password and every route since it loaded joined two of
    the hub's servers, which says nothing of any time before the record; 1 when another process
    held one or may have been handed the password, or a log line may hold it (treat the route
    password as read, cut its reach, rotate the password, then record and check again); 2 when it
    could not read all it needs, or the record is of another cluster, when authorization is not in
    force, left no line of the reload that loaded it, or loaded within 10 s of a pod's start, when
    the mesh is not whole or the servers do not hold one password, when a pod's /routez still lists
    a closing route, with no address, to another hub server after the check's reads, when a route
    connection from another address named no server or was still open when the log was read, when
    the log holds no hangup that began the reload that loaded authorization, when the log holds a
    line in the server's form the server did not write, or when a pod changed during the check; and
    it refuses, exit 2, a record whose namespace, StatefulSet or pod name is not a DNS label, whose
    pod uid is not a UUID, or whose CA entry is not a 64-hex SHA-256, naming the field.
`

// timeout bounds a command's reads of the hub: each kubectl call, each wait for a port-forward to
// listen, and each read through one. A port-forward's own process runs under no deadline; Close
// stops it when the command ends.
const timeout = 5 * time.Minute

// Command runs `envoy-infra routes` on args, the words after "routes", reading the hub through
// the Source open makes, and returns its exit code.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, open Opener) int {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "-h", "-help", "--help":
		stderrf(stderr, "%s", usageText)
		return 0
	case "record", "check":
	default:
		// The word given is not echoed, as the rest of the command echoes none: a seed pasted there
		// must not reach the terminal.
		stderrf(stderr, "envoy-infra routes: the subcommand is record or check\n")
		stderrf(stderr, "%s", usageText)
		return 2
	}
	fs := flag.NewFlagSet("envoy-infra routes "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var target Target
	var out, recordPath string
	fs.StringVar(&target.Namespace, "namespace", "", "the hub's namespace")
	fs.StringVar(&target.StatefulSet, "statefulset", "", "the hub's StatefulSet")
	fs.StringVar(&target.Context, "context", "", "the kubeconfig context")
	fs.StringVar(&target.Kubectl, "kubectl", "kubectl", "the kubectl to run")
	fs.IntVar(&target.RoutePort, "route-port", 6222, "the pods' route port")
	if sub == "record" {
		fs.StringVar(&out, "out", "", "the file the record is written to")
	} else {
		fs.StringVar(&recordPath, "record", "", "the file routes record wrote")
		fs.IntVar(&target.MonitorPort, "monitor-port", 8222, "the pods' monitoring port")
	}
	usage := func(problem string) int {
		stderrf(stderr, "envoy-infra routes %s: %s\n", sub, problem)
		stderrf(stderr, "%s", usageText)
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			stderrf(stderr, "%s", usageText)
			return 0
		}
		// The flag package's message quotes the word or value it refused; this one does not.
		return usage("a flag it does not take, or a value it cannot parse")
	}
	if fs.NArg() > 0 {
		return usage(fmt.Sprintf("it takes no words after its flags, and was given %d", fs.NArg()))
	}
	if target.Namespace == "" || target.StatefulSet == "" {
		return usage("--namespace and --statefulset are required")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if sub == "record" && out == "" {
		return usage("--out is required")
	}
	if sub == "check" && recordPath == "" {
		return usage("--record is required")
	}
	type portFlag struct {
		name  string
		value int
	}
	ports := []portFlag{{"--route-port", target.RoutePort}}
	if sub == "check" {
		ports = append(ports, portFlag{"--monitor-port", target.MonitorPort})
	}
	for _, port := range ports {
		if port.value < 1 || port.value > 65535 {
			return usage(port.name + " is a port, 1 to 65535")
		}
	}
	if sub == "record" {
		return record(ctx, target, out, stdout, stderr, open)
	}
	return check(ctx, target, recordPath, stdout, stderr, open)
}

func record(ctx context.Context, target Target, out string, stdout, stderr io.Writer, open Opener) int {
	src, err := open(target)
	if err != nil {
		stderrf(stderr, "envoy-infra routes record: %v\n", err)
		return 2
	}
	defer closeSource(src, stderr, "envoy-infra routes record")
	// The cluster first: its read refuses a server kubectl's errors could print, before any call
	// that reads an object of the cluster, and kubectl's Source learns there the kubeconfig text its
	// later errors must not show; that Source refuses any other read before it (ErrClusterNotRead).
	cluster, err := src.Cluster(ctx)
	if err != nil {
		stderrf(stderr, "envoy-infra routes record: not recorded: which cluster it reads is not known: %v\n", err)
		return 2
	}
	rec, err := Take(ctx, src, target.Namespace, target.StatefulSet, time.Now())
	if err != nil {
		stderrf(stderr, "envoy-infra routes record: not recorded: %v\n", err)
		return 2
	}
	rec.Cluster = cluster
	body, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		stderrf(stderr, "envoy-infra routes record: %v\n", err)
		return 2
	}
	if err := os.WriteFile(out, append(body, '\n'), 0o644); err != nil {
		stderrf(stderr, "envoy-infra routes record: not recorded: %v\n", err)
		return 2
	}
	_, err = fmt.Fprintf(stdout, "recorded the %d pods of %s/%s through context %q of the cluster at %q at %s in %s\n", len(rec.Pods), rec.Namespace,
		rec.StatefulSet, rec.Cluster.Context, rec.Cluster.Server, rec.RecordedAt.Format(time.RFC3339), out)
	if err == nil {
		_, err = fmt.Fprintln(stdout, "the record is valid only for a secretKey that has never been under authorization: after a rollback below authorization, "+
			"or any exit 1 of routes check, rotate to a new secretKey and record at its env stage (docs/nats-hub.md, Route authorization)")
	}
	if err != nil {
		stderrf(stderr, "envoy-infra routes record: recorded in %s, but could not print its summary and the record's limits: %v\n", out, err)
	}
	return 0
}

func check(ctx context.Context, target Target, recordPath string, stdout, stderr io.Writer, open Opener) int {
	rec, err := readRecord(recordPath)
	if err != nil {
		stderrf(stderr, "envoy-infra routes check: %v\n", err)
		return 2
	}
	if rec.Namespace != target.Namespace || rec.StatefulSet != target.StatefulSet {
		stderrf(stderr, "envoy-infra routes check: %s is the record of %s/%s, not of %s/%s\n", recordPath,
			rec.Namespace, rec.StatefulSet, target.Namespace, target.StatefulSet)
		return 2
	}
	src, err := open(target)
	if err != nil {
		stderrf(stderr, "envoy-infra routes check: %v\n", err)
		return 2
	}
	defer closeSource(src, stderr, "envoy-infra routes check")
	// The cluster first, as record reads it: its read refuses a server kubectl's errors could print,
	// and kubectl's Source learns there the kubeconfig text its later errors must not show; that
	// Source refuses any other read before it (ErrClusterNotRead).
	cluster, err := src.Cluster(ctx)
	if err != nil {
		stderrf(stderr, "envoy-infra routes check: which cluster it reads is not known: %v\n", err)
		return 2
	}
	if err := sameCluster(rec.Cluster, cluster); err != nil {
		stderrf(stderr, "envoy-infra routes check: %s %v\n", recordPath, err)
		return 2
	}
	report := Check(ctx, src, rec)
	verdict := report.Verdict()
	var printErr error
	for _, f := range report.Findings {
		if _, printErr = fmt.Fprintln(stdout, f); printErr != nil {
			break
		}
	}
	if printErr == nil {
		switch verdict {
		case Clean:
			_, printErr = fmt.Fprintf(stdout, "clean: authorization is in force on the %d pods of %s/%s, every route joins two of the hub's servers, and their logs "+
				"since the record of %s name no failed reload and, since authorization loaded, no other peer\n",
				len(rec.Pods), rec.Namespace, rec.StatefulSet, rec.RecordedAt.Format(time.RFC3339))
		case PasswordRead:
			_, printErr = fmt.Fprintln(stdout, "password read: treat the route password as read; cut the reach of each process named above, rotate the password "+
				"(docs/nats-hub.md, Route authorization), and end the rotation with routes record and routes check again")
		default:
			_, printErr = fmt.Fprintln(stdout, "unknown: the check could not read all it needs, or the hub is not yet fit to judge, or it can neither condemn nor clear "+
				"a process named above, so it concludes nothing; fix or find what is named above and run it again")
		}
	}
	if printErr != nil {
		stderrf(stderr, "envoy-infra routes check: the verdict is %s, exit %d, but its findings and its line could not be printed: %v\n", verdict, verdict, printErr)
	}
	return int(verdict)
}

// closeSource reports on stderr a port-forward Close could not stop, which may still be running.
func closeSource(src Source, stderr io.Writer, program string) {
	if err := src.Close(); err != nil {
		stderrf(stderr, "%s: %v\n", program, err)
	}
}

// stderrf drops a failed write: stderr is where a failure is reported, so it has nowhere else to
// go, and the exit code still carries the outcome.
func stderrf(stderr io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(stderr, format, args...)
}

// readRecord decodes the record at path, refusing a field it does not know, a record that names no
// pod, and a field of another form than routes record writes (recordFieldsForm).
func readRecord(path string) (Record, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return Record{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var rec Record
	if err := dec.Decode(&rec); err != nil {
		return Record{}, fmt.Errorf("decode the record %s: %w", path, err)
	}
	if len(rec.Pods) == 0 {
		return Record{}, fmt.Errorf("the record %s names no pod", path)
	}
	if err := recordFieldsForm(rec); err != nil {
		return Record{}, fmt.Errorf("the record %s: %w", path, err)
	}
	return rec, nil
}

// The forms of a record's fields that check prints unquoted: a namespace, StatefulSet or pod name
// is a DNS label, as Kubernetes holds each; a pod's uid is a UUID, as Kubernetes gives each pod;
// and a CA entry is a SHA-256 in hex, as caCertificates writes it.
var (
	dnsLabel     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	podUID       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	sha256InHex  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	recordFields = "a record file is text a person or a process can edit, and check prints this field to the terminal"
)

// recordFieldsForm refuses a record whose namespace, StatefulSet or pod name is no DNS label,
// whose pod uid is no UUID, or whose CA entry is no SHA-256 in hex, naming the field and not its
// value, which could hold an escape sequence for the operator's terminal. The context and the
// server are printed quoted, so any value of theirs is safe to print.
func recordFieldsForm(rec Record) error {
	if !dnsLabel.MatchString(rec.Namespace) {
		return fmt.Errorf("its namespace is no DNS label (%s)", recordFields)
	}
	if !dnsLabel.MatchString(rec.StatefulSet) {
		return fmt.Errorf("its statefulSet is no DNS label (%s)", recordFields)
	}
	for i, ca := range rec.Cluster.CA {
		if !sha256InHex.MatchString(ca) {
			return fmt.Errorf("its cluster.caCertificates[%d] is no SHA-256 in hex (%s)", i, recordFields)
		}
	}
	for i, p := range rec.Pods {
		if !dnsLabel.MatchString(p.Name) {
			return fmt.Errorf("its pods[%d].name is no DNS label (%s)", i, recordFields)
		}
		if !podUID.MatchString(p.UID) {
			return fmt.Errorf("its pods[%d].uid is no UUID (%s)", i, recordFields)
		}
	}
	return nil
}
