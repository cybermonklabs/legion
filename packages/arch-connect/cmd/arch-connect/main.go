package main

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	joiner "github.com/cybermonklabs/legion/packages/arch-connect/join"
)

var modulePaths = []string{"packages/envoy", "packages/daemon"}
var kindOrder = []string{"nats", "http", "github-webhook", "sql", kindProcess, kindKubernetes, kindStream}

type kindCount struct {
	Rows int    `json:"rows"`
	Open int    `json:"open"`
	How  string `json:"how"`
}

type generator struct {
	Command []string `json:"command"`
	Version string   `json:"version"`
}

func commandWords(prefix, args []string) []string {
	out := slices.Clone(prefix)
	for _, a := range args {
		if name, value, ok := strings.Cut(a, "="); ok && filepath.IsAbs(value) {
			a = name + "=" + filepath.Base(value)
		} else if filepath.IsAbs(a) {
			a = filepath.Base(a)
		}
		out = append(out, a)
	}
	return out
}

type document struct {
	Format    string               `json:"format"`
	Commit    string               `json:"commit"`
	Generator generator            `json:"generator"`
	Kinds     map[string]kindCount `json:"kinds"`
	Rows      []row                `json:"rows"`
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "recorded" {
		if err := recordedMain(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && joiner.IsCommand(os.Args[1]) {
		os.Exit(joiner.Main(os.Args[1], os.Args[2:]))
	}
	repo := flag.String("repo", "", "Legion Git checkout, or an unpacked archive when using --archive-base")
	out := flag.String("out", "", "output JSON file")
	revision := flag.String("revision", "HEAD", "Git revision to analyze")
	archiveBase := flag.String("archive-base", "", "full source commit of an unpacked module archive used for a scratch comparison")
	flag.StringVar(&reachPlacementOut, "placement", "", "also write the legion-placement/1 file here")
	ompRepo := flag.String("omp-repo", "", "Oh My Pi Git clone holding the release Legion's .omp-pin names, read for the tables Oh My Pi's session store creates (with --ts-dependencies)")
	tsDependencies := flag.String("ts-dependencies", "", "node_modules directory holding the typescript package, run with bun to read Oh My Pi's session store")
	flag.Parse()
	if *repo == "" || *out == "" || flag.NArg() != 0 || (*archiveBase != "" && *revision != "HEAD") || (*ompRepo == "") != (*tsDependencies == "") {
		flag.Usage()
		os.Exit(2)
	}
	if err := generate(*repo, *out, *revision, *archiveBase, *ompRepo, *tsDependencies); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(repo, out, revision, archiveBase, ompRepo, tsDependencies string) error {
	root, err := filepath.Abs(repo)
	if err != nil {
		return err
	}
	checkout := root
	var commit string
	if archiveBase == "" {
		commit, err = git(root, "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
		if err != nil {
			return err
		}
		archive, err := os.MkdirTemp("", "connect-source-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(archive)
		if err := extract(root, archive, commit); err != nil {
			return err
		}
		root = archive
	} else {
		if _, err := hex.DecodeString(archiveBase); err != nil || len(archiveBase) != 40 {
			return fmt.Errorf("--archive-base requires a full Git commit SHA")
		}
		commit = archiveBase
	}
	omp, err := sqlOmpFromFlags(checkout, commit, archiveBase != "", ompRepo, tsDependencies)
	if err != nil {
		return err
	}
	version, err := git(".", "log", "-1", "--format=%H", "--", ".")
	if err != nil {
		return fmt.Errorf("locate generator version: %w", err)
	}
	if version == "" {
		version = "uncommitted"
	}
	doc := document{
		Format: "legion-connections/2", Commit: commit, Generator: generator{commandWords([]string{"go", "run", "./cmd/arch-connect"}, os.Args[1:]), version},
		Kinds: map[string]kindCount{
			"nats":           {How: "Go types identify NATS calls. SSA traces subjects, stream and consumer filters, and key-value accesses. A YAML parser reads the nats_jetstream inputs of Redpanda Connect configs. Compiled filters join matching sends to resolved receivers."},
			"http":           {How: "Go SSA resolves router registrations, the main packages that serve them (reachability from each main), and websocket upgrades. Client requests and websocket dials resolve their path through constants, fmt.Sprintf, url.JoinPath, escapes, path builders and the callers of wrappers; a client joins the one route that its method and path match most specifically."},
			"github-webhook": {How: "Listener mux registrations and SSA data flow from the GitHub event header identify the handler and event branches. A route whose handler passes the X-Hub-Signature-256 header to a verifier, on a path the route's own table constants and the request method test allow, is a GitHub webhook receiver too."},
			"sql":            {How: "Go SSA resolves SQL passed to typed database calls (constant lists, struct fields and the callers of wrappers included). The PostgreSQL parser gives each table a via entry with its role. SSA traces the call's handle to a type that a module's embedded migrations, or its own CREATE TABLE statements, are applied through; that type's package names the store. Each migration file the code applies gives one row per CREATE, RENAME or DROP of a table. " + omp.describe()},
			kindProcess:      {How: agentKinds[kindProcess]},
			kindKubernetes:   {How: agentKinds[kindKubernetes]},
			kindStream:       {How: agentKinds[kindStream]},
		},
	}
	var worlds []*world
	var routes []route
	for _, path := range modulePaths {
		dir := filepath.Join(root, path)
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
			if errors.Is(err, os.ErrNotExist) && archiveBase != "" {
				continue
			}
			return err
		}
		w, err := load(root, dir)
		if err != nil {
			return err
		}
		worlds = append(worlds, w)
		found := w.routes()
		routes = append(routes, found...)
		doc.Rows = append(doc.Rows, w.github(found)...)
		doc.Rows = append(doc.Rows, w.sqlWith(omp)...)
	}
	if len(worlds) == 0 {
		return fmt.Errorf("no Envoy or daemon module found at %s", root)
	}
	doc.Rows = append(doc.Rows, natsRows(worlds...)...)
	doc.Rows = append(doc.Rows, routeRows(routes)...)
	for _, w := range worlds {
		doc.Rows = append(doc.Rows, w.httpCallRows(routes)...)
	}
	doc.Rows = append(doc.Rows, agentRows(worlds...)...)
	if len(doc.Rows) == 0 {
		return fmt.Errorf("no crossings found in the loaded modules")
	}
	doc.Rows = sortRows(doc.Rows)
	for _, r := range doc.Rows {
		count := doc.Kinds[r.Kind]
		count.Rows++
		if _, ok := r.To.(openEnd); ok {
			count.Open++
		}
		doc.Kinds[r.Kind] = count
	}
	addCallers(doc.Rows, worlds...)
	describeNATSCallerEvidence(doc.Rows)
	reach := reachCompute(doc, worlds...)
	if err := writeDocument(out, withDeclarations(reach.document(), worlds...)); err != nil {
		return err
	}
	if err := reach.writePlacement(root); err != nil {
		return err
	}
	for _, k := range kindOrder {
		stat := doc.Kinds[k]
		fmt.Printf("%s %d rows, %d open\n", k, stat.Rows, stat.Open)
	}
	return nil
}

func sortRows(rows []row) []row {
	slices.SortFunc(rows, compareRows)
	return slices.CompactFunc(rows, func(a, b row) bool { return compareRows(a, b) == 0 })
}

func compareRows(a, b row) int {
	if c := cmp.Or(cmp.Compare(slices.Index(kindOrder, a.Kind), slices.Index(kindOrder, b.Kind)), cmp.Compare(cmp.Or(a.Call, a.Name), cmp.Or(b.Call, b.Name))); c != 0 {
		return c
	}
	if a.From[0] != b.From[0] {
		if stableEndLess(a.From[0], b.From[0]) {
			return -1
		}
		if stableEndLess(b.From[0], a.From[0]) {
			return 1
		}
		if c := cmp.Compare(a.From[0].Expr, b.From[0].Expr); c != 0 {
			return c
		}
	}
	if c := cmp.Compare(a.Join.Detail, b.Join.Detail); c != 0 {
		return c
	}
	if a.Kind == "sql" {
		if c := sqlCompareVias(a.Via, b.Via); c != 0 {
			return c
		}
	}
	return cmp.Or(compareTo(a.To, b.To), slices.CompareFunc(a.Via, b.Via, compareVia))
}

func compareVia(x, y via) int { return cmp.Compare(viaText(x), viaText(y)) }

func viaText(v via) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("a via that JSON cannot write: %v", err))
	}
	return string(data)
}

func compareTo(to, other any) int {
	switch aa := to.(type) {
	case openEnd:
		if bb, ok := other.(openEnd); ok {
			return cmp.Compare(aa.Reason, bb.Reason)
		}
		return -1
	case natsThingEnd:
		switch bb := other.(type) {
		case natsThingEnd:
			return cmp.Compare(aa.Thing, bb.Thing)
		case openEnd:
			return 1
		}
		return -1
	case []end:
		if bb, ok := other.([]end); ok {
			return slices.CompareFunc(aa, bb, func(x, y end) int {
				if x == y {
					return 0
				}
				if stableEndLess(x, y) {
					return -1
				}
				if stableEndLess(y, x) {
					return 1
				}
				return cmp.Compare(x.Expr, y.Expr)
			})
		}
		return 1
	case agentOutsideEnd:
		if bb, ok := other.(agentOutsideEnd); ok {
			return cmp.Compare(aa.Thing, bb.Thing)
		}
		if _, ok := other.(openEnd); ok {
			return 1
		}
		if _, ok := other.(natsThingEnd); ok {
			return 1
		}
		return -1
	}
	return 0
}

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	data, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, data)
	}
	return strings.TrimSpace(string(data)), nil
}

func extract(repo, dst, revision string) error {
	args := append([]string{"archive", "--format=tar", revision}, append(slices.Clone(modulePaths), reachArchivePaths...)...)
	archive := exec.Command("git", args...)
	archive.Dir = repo
	archive.Stderr = os.Stderr
	pipe, err := archive.StdoutPipe()
	if err != nil {
		return err
	}
	unpack := exec.Command("tar", "-xf", "-", "-C", dst)
	unpack.Stdin = pipe
	unpack.Stderr = os.Stderr
	if err := archive.Start(); err != nil {
		return err
	}
	unpackErr := unpack.Run()
	pipe.Close()
	return errors.Join(unpackErr, archive.Wait())
}

func writeDocument(path string, doc declaredDocument) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".arch-connect-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0644); err != nil {
		tmp.Close()
		return err
	}
	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := errors.Join(enc.Encode(doc), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
