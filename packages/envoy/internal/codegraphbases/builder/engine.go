package builder

import (
	"archive/tar"
	"bufio"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/procgroup"
)

const (
	engineBundle  = "codegraph-linux-x64"
	engineArchive = engineBundle + ".tar.gz"
)

var ErrEngineMismatch = errors.New("engine-mismatch")

// ErrEngineOutputMalformed is engine output that the builder could not decode. Ruling 145: Go's
// JSON decoder copies the number or string it could not store into its error, so an error with
// this cause holds a fixed text and no byte of the engine's output.
var ErrEngineOutputMalformed = errors.New("engine-output-malformed")

// engineInvariantCodes are the codes that the engine prints as {"invariant": <code>} with exit
// status 4. From sjawhar/codegraph ec85bcba8307c049f2f6858b28fe58445a746071 (the same set at the
// t3s head 9a6282cd): src/bin/codegraph.ts:989-991 prints BaseInvariantError.invariant, and each
// BaseInvariantError is built with one of these literals: src/shared/base-invariants.ts:15,16
// (quick_check), 23,27 (edge_endpoints), 35 (nodes_fts), 44,49,52 (manifest_files);
// src/shared/base-resolution-replay.ts:93,116,119,126,129 (raw_facts), 152,157
// (resolution_scope); src/shared/base-resolution-scope.ts:148 (dependency_selection), 154
// (raw_facts); src/shared/base-reuse.ts:67 (extraction_context), 85 (raw_facts);
// src/shared/build.ts:179,300 (extraction_context), 380 (manifest_files); src/shared/store.ts:143
// (extraction_context). The builder pins no engine revision of its own: the release comes from
// the request's engine row.
var engineInvariantCodes = []string{"dependency_selection", "edge_endpoints", "extraction_context", "manifest_files",
	"nodes_fts", "quick_check", "raw_facts", "resolution_scope"}

// engineInvariant passes on a code of engineInvariantCodes. Any other value becomes
// "unrecognized-" and the first 12 hex digits of its SHA-256, and no other byte of it (ruling 145).
func engineInvariant(reported string) string {
	if slices.Contains(engineInvariantCodes, reported) {
		return reported
	}
	digest := sha256.Sum256([]byte(reported))
	return "unrecognized-" + hex.EncodeToString(digest[:6])
}

// checkEngineSettings refuses a setting that the engine does not read (ruling 187). Such a row can
// never give its engine hash, so the refusal is an engine mismatch: no retry, and a person corrects
// the release or its record (spec, Builder Jobs, update step 1 and the outcome table).
func checkEngineSettings(settings map[string]string) error {
	for name := range settings {
		if err := codegraphbases.CheckEngineSetting(name); err != nil {
			return fmt.Errorf("%w: %w", ErrEngineMismatch, err)
		}
	}
	return nil
}

type EngineInputs struct {
	ReleaseBaseURL string
	Release        string
	ArchiveSHA256  string
	EngineHash     string
	WorkDir        string
	Settings       map[string]string
}

type Codegraph struct {
	launcher string
	workDir  string
	settings []string
}

type BuildInputs struct {
	Store        string
	Repo         string
	Branch       string
	SourceClone  string
	Commit       string
	Parent       string
	Generation   string
	TracePath    string
	RepositoryID int64
	observePhase func(context.Context, enginePhase) error
	// observeMemoryBound, when set, receives the engine's memory bound just before the engine starts.
	observeMemoryBound func(memoryBound)
	// cgroupRoot and cgroupMembership replace /sys/fs/cgroup and /proc/self/cgroup in tests.
	cgroupRoot, cgroupMembership string
}

type BuildOutput struct {
	Generation   string
	ManifestPath string
	DatabasePath string
	LeasePath    string
	PeakRSSBytes int64
	WriteBytes   *int64
}

type InvariantError struct {
	Invariant string
}

func (e *InvariantError) Error() string { return "codegraph base invariant failed: " + e.Invariant }

// EngineFailure is a failed engine build or update. Diagnostic holds the first 4 KiB of the
// engine's stderr, which can hold repository paths and source text. Ruling 145 keeps that text out
// of logs, pod output and receipts, so Error() gives only its size and SHA-256, and Diagnostic
// stays in memory for code that decides on it.
type EngineFailure struct {
	Verb       string
	Err        error
	Diagnostic []byte
}

func (e *EngineFailure) Error() string {
	message := "codegraph base " + e.Verb + ": " + e.Err.Error()
	if len(e.Diagnostic) == 0 {
		return message
	}
	digest := sha256.Sum256(e.Diagnostic)
	return fmt.Sprintf("%s; stderr withheld: %d bytes, sha256 %s", message, len(e.Diagnostic), hex.EncodeToString(digest[:]))
}

func (e *EngineFailure) Unwrap() error { return e.Err }

func PrepareEngine(ctx context.Context, in EngineInputs) (*Codegraph, error) {
	if !filepath.IsAbs(in.WorkDir) || !sha256ID.MatchString(in.ArchiveSHA256) || !sha256ID.MatchString(in.EngineHash) {
		return nil, errors.New("engine requires an absolute work directory, an archive SHA-256 and an engine hash")
	}
	base, err := url.Parse(in.ReleaseBaseURL)
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" ||
		!fs.ValidPath(in.Release) || in.Release == "." || strings.ContainsAny(in.Release, "/\\") {
		return nil, errors.New("engine requires an HTTP(S) release base URL and a single release tag")
	}
	if err := checkEngineSettings(in.Settings); err != nil {
		return nil, err
	}
	var settings []string
	for name, value := range in.Settings {
		settings = append(settings, name+"="+value)
	}
	slices.Sort(settings)

	dir, err := os.MkdirTemp(in.WorkDir, "engine-")
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = os.RemoveAll(dir)
		}
	}()
	release := base.JoinPath(url.PathEscape(in.Release))
	if err := downloadEngine(ctx, release, in.ArchiveSHA256, dir); err != nil {
		return nil, err
	}
	engine := &Codegraph{
		launcher: filepath.Join(dir, engineBundle, "bin", "codegraph"),
		workDir:  dir,
		settings: settings,
	}
	cmd := builderCommand(ctx, engine.launcher, "base", "engine-id")
	cmd.Dir = dir
	cmd.Env = append(builderProcessEnv(dir), settings...)
	body, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("codegraph base engine-id: %w", err)
	}
	var reported struct {
		Hash string `json:"hash"`
	}
	if err := json.Unmarshal(body, &reported); err != nil || !sha256ID.MatchString(reported.Hash) {
		return nil, fmt.Errorf("%w: codegraph base engine-id returned no valid engine hash", ErrEngineMismatch)
	}
	if reported.Hash != in.EngineHash {
		return nil, fmt.Errorf("%w: engine hash is %s, expected %s", ErrEngineMismatch, reported.Hash, in.EngineHash)
	}
	ready = true
	return engine, nil
}

func releaseAsset(ctx context.Context, release *url.URL, name string) (io.ReadCloser, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, release.JoinPath(name).String(), nil)
	if err != nil {
		return nil, fmt.Errorf("make request for %s: %w", name, err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", name, err)
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("download %s: HTTP %d", name, response.StatusCode)
	}
	return response.Body, nil
}

func publishedArchiveDigest(ctx context.Context, release *url.URL) (string, error) {
	body, err := releaseAsset(ctx, release, "SHA256SUMS")
	if err != nil {
		return "", err
	}
	defer body.Close()
	const maxSize = 64 * 1024
	data, err := io.ReadAll(io.LimitReader(body, maxSize+1))
	if err != nil {
		return "", fmt.Errorf("read SHA256SUMS: %w", err)
	}
	if len(data) > maxSize {
		return "", fmt.Errorf("%w: SHA256SUMS exceeds %d bytes", ErrEngineMismatch, maxSize)
	}
	var digest string
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != engineArchive {
			continue
		}
		if digest != "" || !sha256ID.MatchString(fields[0]) {
			return "", fmt.Errorf("%w: SHA256SUMS has an invalid or repeated digest for %s", ErrEngineMismatch, engineArchive)
		}
		digest = fields[0]
	}
	if digest == "" {
		return "", fmt.Errorf("%w: SHA256SUMS has no digest for %s", ErrEngineMismatch, engineArchive)
	}
	return digest, nil
}

func downloadEngine(ctx context.Context, release *url.URL, pinned, dir string) error {
	published, err := publishedArchiveDigest(ctx, release)
	if err != nil {
		return err
	}
	body, err := releaseAsset(ctx, release, engineArchive)
	if err != nil {
		return err
	}
	defer body.Close()
	archive, err := os.CreateTemp(dir, "archive-")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(archive, hash), body); err != nil {
		return fmt.Errorf("read %s: %w", engineArchive, err)
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != published {
		return fmt.Errorf("%w: %s has SHA-256 %s, SHA256SUMS lists %s", ErrEngineMismatch, engineArchive, actual, published)
	}
	if actual != pinned {
		return fmt.Errorf("%w: %s has SHA-256 %s, pinned digest is %s", ErrEngineMismatch, engineArchive, actual, pinned)
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return unpackEngineArchive(ctx, archive, dir)
}

func unpackEngineArchive(ctx context.Context, source io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	zip, err := gzip.NewReader(source)
	if err != nil {
		return fmt.Errorf("open engine archive: %w", err)
	}
	defer zip.Close()
	archive := tar.NewReader(archiveReader{ctx, zip})
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read engine archive: %w", err)
		}
		name := strings.TrimSuffix(header.Name, "/")
		if !fs.ValidPath(name) || (name != engineBundle && !strings.HasPrefix(name, engineBundle+"/")) {
			return fmt.Errorf("engine archive path %q is outside %s", header.Name, engineBundle)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := root.MkdirAll(filepath.Dir(name), 0700); err != nil {
				return err
			}
			file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600|os.FileMode(header.Mode)&0100)
			if err != nil {
				return err
			}
			_, err = io.Copy(file, archive)
			if err := errors.Join(err, file.Close()); err != nil {
				return fmt.Errorf("extract engine file %q: %w", name, err)
			}
		default:
			return fmt.Errorf("unsupported engine archive entry %q (type %q)", name, header.Typeflag)
		}
	}
	if _, err := io.Copy(io.Discard, archiveReader{ctx, zip}); err != nil {
		return fmt.Errorf("finish engine archive: %w", err)
	}
	return nil
}

type archiveReader struct {
	ctx context.Context
	io.Reader
}

func (r archiveReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(b)
}

func (c *Codegraph) Build(ctx context.Context, in BuildInputs) (BuildOutput, error) {
	if _, err := sourceRepository(in.Repo); err != nil {
		return BuildOutput{}, err
	}
	if !filepath.IsAbs(in.Store) || !filepath.IsAbs(in.SourceClone) || in.Branch == "" ||
		in.RepositoryID <= 0 || !commitID.MatchString(in.Commit) || !canonicalUUID(in.Generation) ||
		(in.Parent != "" && (!canonicalUUID(in.Parent) || in.Parent == in.Generation)) {
		return BuildOutput{}, errors.New("base build requires absolute store and source paths, a repository ID, a branch, a full commit and a new generation UUID")
	}
	generationDir := filepath.Join(in.Store, in.Repo, "bases", in.Generation)
	if _, err := os.Lstat(generationDir); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return BuildOutput{}, fmt.Errorf("base generation %s already exists", in.Generation)
		}
		return BuildOutput{}, err
	}
	private, err := os.MkdirTemp(c.workDir, "build-")
	if err != nil {
		return BuildOutput{}, err
	}
	defer os.RemoveAll(private)
	config := filepath.Join(private, "shared.json")
	cfg, err := json.Marshal(map[string]any{
		"store": in.Store,
		"repositories": []map[string]any{{
			"repo": in.Repo, "repositoryId": in.RepositoryID, "defaultBranch": in.Branch, "sourceClone": in.SourceClone,
		}},
	})
	if err != nil {
		return BuildOutput{}, err
	}
	if err := os.WriteFile(config, cfg, 0600); err != nil {
		return BuildOutput{}, err
	}
	stdout, err := os.Create(filepath.Join(private, "stdout"))
	if err != nil {
		return BuildOutput{}, err
	}
	defer stdout.Close()
	stderr, err := os.Create(filepath.Join(private, "stderr"))
	if err != nil {
		return BuildOutput{}, err
	}
	defer stderr.Close()
	verb, flag, rev := "build", "--commit", in.Commit
	if in.Parent != "" {
		verb, flag, rev = "update", "--parent", in.Parent
	}
	// Unreadable membership leaves engineMemoryBound with the Job's rendered memory limit.
	membership, _ := os.ReadFile(cmp.Or(in.cgroupMembership, jobCgroupMembership))
	bound := engineMemoryBound(cmp.Or(in.cgroupRoot, jobCgroupRoot), membership)
	cmd := builderCommand(ctx, c.launcher, "base", verb, "--repo", in.Repo, flag, rev, "--generation", in.Generation)
	cmd.Dir = private
	// The bound's settings follow the engine settings, and exec keeps only the last value of a name.
	cmd.Env = append(builderProcessEnv(private), c.settings...)
	cmd.Env = append(append(cmd.Env, "CODEGRAPH_SHARED_CONFIG="+config), bound.environment()...)
	if in.TracePath != "" {
		if !filepath.IsAbs(in.TracePath) {
			return BuildOutput{}, errors.New("CODEGRAPH_TRACE_PARSE path must be absolute")
		}
		trace, err := os.OpenFile(in.TracePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return BuildOutput{}, fmt.Errorf("create parser trace: %w", err)
		}
		if err := trace.Close(); err != nil {
			return BuildOutput{}, err
		}
		cmd.Env = append(cmd.Env, "CODEGRAPH_TRACE_PARSE="+in.TracePath, "CODEGRAPH_TRACE_PARSE_COMPLETE=1")
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if in.observeMemoryBound != nil {
		in.observeMemoryBound(bound)
	}
	var runErr error
	if in.observePhase != nil {
		var traceErr error
		runErr, traceErr = runTracedEngine(ctx, cmd, filepath.Join(private, "shared-phases.jsonl"), in.observePhase)
		if traceErr != nil {
			return BuildOutput{}, traceErr
		}
	} else {
		runErr = cmd.Run()
	}
	if ctx.Err() != nil {
		return BuildOutput{}, ctx.Err()
	}
	if _, err := stdout.Seek(0, io.SeekStart); err != nil {
		return BuildOutput{}, err
	}
	if runErr != nil {
		var exit *exec.ExitError
		if errors.As(runErr, &exit) && exit.ExitCode() == 4 {
			var report struct {
				Invariant string `json:"invariant"`
			}
			if err := decodeEngineOutput(io.LimitReader(stdout, 4096), &report); err == nil && strings.TrimSpace(report.Invariant) != "" {
				return BuildOutput{}, &InvariantError{Invariant: engineInvariant(report.Invariant)}
			}
		}
		diagnostic, _ := io.ReadAll(io.NewSectionReader(stderr, 0, 4096))
		return BuildOutput{}, &EngineFailure{Verb: verb, Err: runErr, Diagnostic: diagnostic}
	}
	checkIdentity := func(reader io.Reader) error {
		var reported struct {
			Repo, Generation, Commit string
			Parent                   *string
			RepositoryID             int64
		}
		if err := decodeEngineOutput(reader, &reported); err != nil {
			return err
		}
		if reported.Generation != in.Generation || reported.Repo != in.Repo || reported.RepositoryID != in.RepositoryID ||
			reported.Commit != in.Commit || (reported.Parent == nil && in.Parent != "") ||
			(reported.Parent != nil && *reported.Parent != in.Parent) {
			return errors.New("manifest is for a different build")
		}
		return nil
	}
	if err := checkIdentity(stdout); err != nil {
		return BuildOutput{}, fmt.Errorf("read codegraph base %s manifest report: %w", verb, err)
	}
	out := BuildOutput{
		Generation:   in.Generation,
		ManifestPath: filepath.Join(generationDir, "manifest.json"),
		DatabasePath: filepath.Join(generationDir, "codegraph.db"),
		LeasePath:    filepath.Join(generationDir, "lease"),
	}
	for _, file := range []string{out.ManifestPath, out.DatabasePath, out.LeasePath} {
		info, err := os.Lstat(file)
		if err != nil {
			return BuildOutput{}, fmt.Errorf("read sealed generation: %w", err)
		}
		if !info.Mode().IsRegular() {
			return BuildOutput{}, fmt.Errorf("sealed generation output %s is not a regular file", file)
		}
	}
	manifest, err := os.Open(out.ManifestPath)
	if err != nil {
		return BuildOutput{}, fmt.Errorf("open sealed generation manifest: %w", err)
	}
	defer manifest.Close()
	if err := checkIdentity(manifest); err != nil {
		return BuildOutput{}, fmt.Errorf("read sealed generation manifest: %w", err)
	}
	if usage, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
		out.PeakRSSBytes = int64(usage.Maxrss)
		if runtime.GOOS == "linux" {
			out.PeakRSSBytes *= 1024
		}
	}
	out.WriteBytes, err = readBuildDiagnostics(stderr, in.TracePath != "")
	if err != nil {
		return BuildOutput{}, err
	}
	return out, nil
}

func decodeEngineOutput(input io.Reader, out any) error {
	decoder := json.NewDecoder(input)
	if err := decoder.Decode(out); err != nil {
		return ErrEngineOutputMalformed
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: unexpected data after the JSON report", ErrEngineOutputMalformed)
	}
	return nil
}

func readBuildDiagnostics(stderr *os.File, trace bool) (*int64, error) {
	if _, err := stderr.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	var written *int64
	scanner := bufio.NewScanner(stderr)
	for scanner.Scan() {
		line := scanner.Text()
		if trace && strings.Contains(line, "CODEGRAPH_TRACE_PARSE is incomplete") {
			return nil, errors.New("codegraph reported an incomplete parser trace")
		}
		if strings.HasPrefix(line, `{"write_bytes":`) {
			var measurement struct {
				Bytes *int64 `json:"write_bytes"`
			}
			if err := json.Unmarshal([]byte(line), &measurement); err != nil {
				return nil, fmt.Errorf("read codegraph write_bytes report: %w", ErrEngineOutputMalformed)
			}
			written = measurement.Bytes
		}
	}
	return written, scanner.Err()
}

type CompressionMeasurement struct {
	Level           int
	RawBytes        int64
	CompressedBytes int64
	Elapsed         time.Duration
}

func CompressDatabaseStream(ctx context.Context, src io.Reader, dst io.Writer) error {
	return compressEngineOutput(ctx, 9, src, dst)
}

func CompressDatabase(ctx context.Context, databasePath, outputPath string) error {
	input, err := os.Open(databasePath)
	if err != nil {
		return err
	}
	defer input.Close()
	return writeCompressedFile(outputPath, func(out io.Writer) error {
		return CompressDatabaseStream(ctx, input, out)
	})
}

func writeCompressedFile(outputPath string, compress func(io.Writer) error) error {
	out, err := os.CreateTemp(filepath.Dir(outputPath), ".compress-")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	err = compress(out)
	if err := errors.Join(err, out.Close()); err != nil {
		return err
	}
	return os.Rename(out.Name(), outputPath)
}

func MeasureCompression(ctx context.Context, databasePath, scratchDir string) ([]CompressionMeasurement, error) {
	input, err := os.Open(databasePath)
	if err != nil {
		return nil, err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return nil, err
	}
	out, err := os.CreateTemp(scratchDir, ".measure-compression-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	var measurements []CompressionMeasurement
	for _, level := range []int{3, 9, 19} {
		if err := out.Truncate(0); err != nil {
			return nil, err
		}
		if _, err := out.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		if _, err := input.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		start := time.Now()
		if err := compressEngineOutput(ctx, level, input, out); err != nil {
			return nil, err
		}
		elapsed := time.Since(start)
		output, err := out.Stat()
		if err != nil {
			return nil, err
		}
		measurements = append(measurements, CompressionMeasurement{
			Level: level, RawBytes: info.Size(), CompressedBytes: output.Size(), Elapsed: elapsed,
		})
	}
	return measurements, nil
}

func compressEngineOutput(ctx context.Context, level int, src io.Reader, dst io.Writer) error {
	cmd := builderCommand(ctx, "zstd", "-q", "-"+strconv.Itoa(level), "-T4", "-c")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C"}
	cmd.Stdin, cmd.Stdout = src, dst
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("zstd level %d: %w", level, err)
	}
	return nil
}

func builderCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	procgroup.Prepare(cmd)
	cmd.WaitDelay = time.Second
	return cmd
}

func builderProcessEnv(private string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + private, "TMPDIR=" + private,
		"XDG_CONFIG_HOME=" + private, "XDG_RUNTIME_DIR=" + private, "XDG_STATE_HOME=" + private, "LC_ALL=C",
	}
	for _, name := range []string{"SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}
