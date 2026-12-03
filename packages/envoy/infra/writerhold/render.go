package writerhold

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"iter"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats-server/v2/conf"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// natsContainer is the nats chart's name for the container that runs nats-server
// (files/stateful-set/nats-container.yaml of chart 2.15.1); its reloader and exporter sidecars
// run beside it.
const natsContainer = "nats"

// ImageRef is the image reference the StatefulSet pins for nats-server, parsed strictly as
// <repository>:<major>.<minor>.<patch>[-<suffix>]@sha256:<64 hex>, for example
// docker.io/library/nats:2.15.1-alpine@sha256:2ae5…: the tag says which release runs, and the
// digest which bytes. The binding compares each pod's running image with Digest and each server's
// /varz version with Version.
type ImageRef struct {
	// Reference is the whole reference as the StatefulSet writes it.
	Reference string
	// Repository is the part before the tag, registry and path included.
	Repository string
	// Tag is the tag, suffix included (2.15.1-alpine).
	Tag string
	// Version is the tag's <major>.<minor>.<patch> (2.15.1), which /varz version reports. The
	// suffix names the image's variant (alpine), not the release, so it is not part of it.
	Version string
	// Digest is sha256:<64 hex>.
	Digest string
}

var (
	imageTag    = regexp.MustCompile(`^((?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*))(-[A-Za-z0-9][A-Za-z0-9._-]*)?$`)
	imageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// parseImageRef parses reference strictly, as ImageRef says; any other shape is UNKNOWN, naming
// the reference: without a digest the hold cannot say which bytes run, and without a release tag it
// cannot say which version /varz must report.
func parseImageRef(reference string) (ImageRef, error) {
	name, digest, found := strings.Cut(reference, "@")
	if !found || !imageDigest.MatchString(digest) {
		return ImageRef{}, unknownf(StepPreflight, nil, "the nats image %q is not pinned by a sha256 digest (<repository>:<major>.<minor>.<patch>[-<suffix>]@sha256:<64 hex>)", reference)
	}
	colon := strings.LastIndex(name, ":")
	if colon <= strings.LastIndex(name, "/") {
		return ImageRef{}, unknownf(StepPreflight, nil, "the nats image %q names no tag (<repository>:<major>.<minor>.<patch>[-<suffix>]@sha256:<64 hex>)", reference)
	}
	repository, tag := name[:colon], name[colon+1:]
	match := imageTag.FindStringSubmatch(tag)
	if repository == "" || strings.ContainsFunc(repository, isSpaceOrControl) || match == nil {
		return ImageRef{}, unknownf(StepPreflight, nil, "the nats image %q is not <repository>:<major>.<minor>.<patch>[-<suffix>]@sha256:<64 hex>", reference)
	}
	return ImageRef{Reference: reference, Repository: repository, Tag: tag, Version: match[1], Digest: digest}, nil
}

func isSpaceOrControl(r rune) bool { return r <= ' ' || r == 0x7f }

// Render is the configuration the clustered hub's servers run, as the hold read it at step 1 from
// the hub's own records: the ConfigMap the nats container mounts, and the StatefulSet that says how
// each pod starts. The proof (ProveBinding) compares each restarted pod against it.
type Render struct {
	// Namespace, ConfigMapName and StatefulSetName name the two objects read.
	Namespace, ConfigMapName, StatefulSetName string
	// ResourceVersion is the ConfigMap's at the read; the proof requires it unchanged.
	ResourceVersion string
	// Files are the ConfigMap's data: each key is one file of the pods' configuration directory
	// (nats.conf and the auth.conf it includes, for the chart).
	Files map[string]string
	// ConfigFile is the key of Files the nats container starts with (its --config).
	ConfigFile string
	// Servers are the declared servers: the StatefulSet's pods, by name.
	Servers []string
	// Image is the pinned nats image.
	Image ImageRef
	// UpdateRevision is the StatefulSet's status.updateRevision: the revision of the pod template
	// read here, which every restarted pod must carry.
	UpdateRevision string
	// ClaimTemplate is the name of the StatefulSet's one volume claim template, the JetStream
	// store; pod p's claim is <ClaimTemplate>-<p>.
	ClaimTemplate string
	// Digests is, for each server whose every configuration variable resolves from the pod spec,
	// the digest nats-server computes over the render as that pod reads it (its /varz
	// config_digest). A server absent here has a variable the operator cannot read (Unresolved).
	Digests map[string]string
	// Unresolved names, for each server, each variable the render references that the reader could
	// not resolve from the pod spec, with its source (a secretKeyRef, as the route credentials of
	// route authorization are): the proof skips that server's digest equality, and the report says
	// why.
	Unresolved map[string][]string
	// AuthUser is the auth service's own static user, the one user auth_callout's auth_users lists,
	// as nats-server's /connz?auth=1 shows its authorized_user: its public nkey for an nkey user,
	// which core renders, else its username (server/client.go getRawAuthUser, v2.15.1:6887-6900).
	// Precondition sets it once check passes, and every declared server's render names the same one.
	AuthUser string

	// parsed is each server's render as nats-server's conf package parses it, for check.
	parsed map[string]map[string]any
}

// Claim is the name of pod's JetStream claim, the StatefulSet's claim template for that pod.
func (r *Render) Claim(pod string) string { return r.ClaimTemplate + "-" + pod }

// natsSpec is what the reader takes from the StatefulSet: how its nats container starts.
type natsSpec struct {
	servers        []string
	image          ImageRef
	configFile     string
	env            []corev1.EnvVar
	envFrom        bool
	claimTemplate  string
	updateRevision string
}

// Precondition is step 1's reading of the render, the hold's precondition: it reads the clustered
// hub's ConfigMap and StatefulSet through hub.Client, the two gets by name the deployment grants
// the operator, and returns the render the hub's pods run once check finds nothing in it that
// admits a writer past the hold. A read that fails or a render that does not parse is UNKNOWN; a
// finding is a Refusal naming each finding.
func Precondition(ctx context.Context, hub KubeHub) (*Render, error) {
	r, err := readRender(ctx, hub)
	if err != nil {
		return nil, err
	}
	if err := r.check(); err != nil {
		return nil, err
	}
	return r, nil
}

// readRender reads the ConfigMap and the StatefulSet, and parses the render once for each declared
// server with the environment that pod's nats container declares (parsePod).
func readRender(ctx context.Context, hub KubeHub) (*Render, error) {
	cm, err := hub.Client.CoreV1().ConfigMaps(hub.Namespace).Get(ctx, hub.ConfigMap, metav1.GetOptions{})
	if err != nil {
		return nil, unknownf(StepPreflight, err, "read ConfigMap %s/%s", hub.Namespace, hub.ConfigMap)
	}
	set, err := hub.Client.AppsV1().StatefulSets(hub.Namespace).Get(ctx, hub.StatefulSet, metav1.GetOptions{})
	if err != nil {
		return nil, unknownf(StepPreflight, err, "read StatefulSet %s/%s", hub.Namespace, hub.StatefulSet)
	}
	spec, err := readNatsSpec(set, hub.ConfigMap)
	if err != nil {
		return nil, err
	}
	if len(cm.BinaryData) > 0 {
		return nil, unknownf(StepPreflight, nil, "ConfigMap %s/%s holds binaryData %v, which the reader does not read", hub.Namespace, hub.ConfigMap, sortedKeys(cm.BinaryData))
	}
	if _, ok := cm.Data[spec.configFile]; !ok {
		return nil, unknownf(StepPreflight, nil, "ConfigMap %s/%s holds no %s, the file the nats container starts with", hub.Namespace, hub.ConfigMap, spec.configFile)
	}
	r := &Render{
		Namespace: hub.Namespace, ConfigMapName: hub.ConfigMap, StatefulSetName: hub.StatefulSet,
		ResourceVersion: cm.ResourceVersion, Files: cm.Data, ConfigFile: spec.configFile,
		Servers: spec.servers, Image: spec.image, UpdateRevision: spec.updateRevision,
		ClaimTemplate: spec.claimTemplate,
		Digests:       map[string]string{}, Unresolved: map[string][]string{}, parsed: map[string]map[string]any{},
	}
	if err := checkIncludes(r); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "writerhold-render-")
	if err != nil {
		return nil, unknownf(StepPreflight, err, "make a directory for the render's files")
	}
	defer func() { _ = os.RemoveAll(dir) }()
	for name, text := range cm.Data {
		// A ConfigMap key is [-._a-zA-Z0-9]+ (Kubernetes validation), so it is one file name; the
		// check stands in case an API server let another through.
		if name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			return nil, unknownf(StepPreflight, nil, "ConfigMap %s/%s holds the key %q, which is no file name", hub.Namespace, hub.ConfigMap, name)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			return nil, unknownf(StepPreflight, err, "write the render's %s", name)
		}
	}
	for _, pod := range spec.servers {
		parsed, digest, unresolved, err := parsePod(dir, r, spec, pod)
		if err != nil {
			return nil, err
		}
		r.parsed[pod] = parsed
		if len(unresolved) > 0 {
			r.Unresolved[pod] = unresolved
		} else {
			r.Digests[pod] = digest
		}
	}
	return r, nil
}

// readNatsSpec reads how the StatefulSet starts nats-server: its pods, the pinned image, the one
// configuration file it starts with and the ConfigMap that file comes from, the container's
// environment, the one claim template and the update revision. Anything but the chart's shape is
// UNKNOWN, naming it: a command, another argument or a second configuration source would make the
// render read here something other than what the pods run.
func readNatsSpec(set *appsv1.StatefulSet, configMap string) (natsSpec, error) {
	where := set.Namespace + "/" + set.Name
	servers, err := statefulSetPods(set)
	if err != nil {
		return natsSpec{}, err
	}
	spec := natsSpec{updateRevision: set.Status.UpdateRevision, servers: servers}
	if spec.updateRevision == "" {
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s reports no status.updateRevision", where)
	}
	var c *corev1.Container
	for i := range set.Spec.Template.Spec.Containers {
		if set.Spec.Template.Spec.Containers[i].Name == natsContainer {
			c = &set.Spec.Template.Spec.Containers[i]
		}
	}
	if c == nil {
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s has no container %q", where, natsContainer)
	}
	image, err := parseImageRef(c.Image)
	if err != nil {
		return natsSpec{}, err
	}
	spec.image = image
	if len(c.Command) > 0 {
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s's nats container sets a command %q; the reader reads only the image's own entrypoint with --config", where, c.Command)
	}
	configPath, ok := configFlag(c.Args)
	if !ok || !path.IsAbs(configPath) || path.Clean(configPath) != configPath {
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s's nats container starts with arguments %q, not --config <absolute file> alone", where, c.Args)
	}
	dir, file := path.Split(configPath)
	dir = path.Clean(dir)
	var volume string
	for _, m := range c.VolumeMounts {
		if path.Clean(m.MountPath) == dir {
			if m.SubPath != "" || m.SubPathExpr != "" {
				return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s mounts %s from a subPath", where, dir)
			}
			volume = m.Name
		}
	}
	var source *corev1.ConfigMapVolumeSource
	for _, v := range set.Spec.Template.Spec.Volumes {
		if v.Name == volume {
			source = v.ConfigMap
		}
	}
	switch {
	case volume == "" || source == nil:
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s's nats container reads %s from no ConfigMap volume", where, configPath)
	case source.Name != configMap:
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s's nats container reads %s from ConfigMap %s, not %s", where, configPath, source.Name, configMap)
	case len(source.Items) > 0:
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s maps ConfigMap %s's keys to other paths (items)", where, configMap)
	}
	spec.configFile = file
	spec.env = c.Env
	spec.envFrom = len(c.EnvFrom) > 0
	if n := len(set.Spec.VolumeClaimTemplates); n != 1 {
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s has %d volume claim templates, not the one JetStream claim", where, n)
	}
	spec.claimTemplate = set.Spec.VolumeClaimTemplates[0].Name
	return spec, nil
}

// configFlag is the configuration file args name, when args are one configuration flag and its
// value alone, in a spelling nats-server's flag set takes (-c, -config, --config; server/opts.go
// ConfigureOptions).
func configFlag(args []string) (string, bool) {
	flags := []string{"-c", "-config", "--config"}
	switch len(args) {
	case 1:
		for _, f := range flags {
			if value, ok := strings.CutPrefix(args[0], f+"="); ok {
				return value, value != ""
			}
		}
	case 2:
		if slices.Contains(flags, args[0]) {
			return args[1], args[1] != ""
		}
	}
	return "", false
}

// envMu serialises parsePod: nats-server's conf package reads a configuration's variables from
// the process environment (conf/parse.go lookupVariable, os.LookupEnv), so a parse as one pod
// reads it sets that environment for the parse's length.
var envMu sync.Mutex

// missingVariable is the variable nats-server's conf parser could not find, from its error
// (v2.15.1 conf/parse.go:389-391); an included file's error wraps the same text.
var missingVariable = regexp.MustCompile(`variable reference for '([^']*)' on line [0-9]+ can not be found`)

// podEnv is one environment variable of the nats container as a pod sees it: its value when the
// reader can know it from the pod spec, else where it comes from.
type podEnv struct {
	value  string
	known  bool
	source string
}

// parsePod parses the render as pod's nats-server parses it: with conf.ParseFileWithChecks, the
// parse under nats-server's conf.ParseFileWithChecksDigest (server/opts.go:1077), over the files in
// dir, with each variable the render references set to the value pod's nats container gives it.
// It sets only the variables the parse asks for, each found from the parser's own "can not be
// found" error, and unsets every name the container declares for the parse's length, so no value of
// the operator's own process stands in for the pod's. A name the container does not declare is
// left as the process holds it, since other goroutines read the environment too; so before the
// parse it reads every name the render references (variableReferences), and one the container does
// not declare that this process's environment holds is UNKNOWN, since the conf parser would read the
// operator's value for it (a name the render defines itself and the environment also holds is
// UNKNOWN too: the scan does not read the render's scopes). A value the container gives that holds
// an include (includePaths) or a variable reference (variableReferences) is UNKNOWN before it is
// set, naming the variable, the pod and the render: nats-server's parser reads a variable's value
// as configuration with no file around it (v2.15.1 conf/parse.go lookupVariable, 474-478), so it
// would open the include relative to this process's working directory, outside the ConfigMap, and
// read the variable from this process's environment. A variable the container takes from a
// source the operator cannot read (a Secret) gets a placeholder and is returned in unresolved, with
// its source: the parse still checks the render around it, and its digest is then not the pod's. A
// variable the container does not declare, a parse that fails, or a value read from a file the
// ConfigMap does not hold is UNKNOWN.
func parsePod(dir string, r *Render, spec natsSpec, pod string) (map[string]any, string, []string, error) {
	env := resolvePodEnv(spec.env, pod, r.Namespace)
	envMu.Lock()
	defer envMu.Unlock()
	saved := map[string]*string{}
	for _, e := range spec.env {
		if _, done := saved[e.Name]; done {
			continue
		}
		saved[e.Name] = nil
		if value, ok := os.LookupEnv(e.Name); ok {
			saved[e.Name] = &value
		}
		_ = os.Unsetenv(e.Name)
	}
	defer func() {
		for name, value := range saved {
			if value == nil {
				_ = os.Unsetenv(name)
			} else {
				_ = os.Setenv(name, *value)
			}
		}
	}()
	for _, name := range sortedKeys(r.Files) {
		for _, ref := range variableReferences(r.Files[name]) {
			if _, declared := env[ref]; declared {
				continue
			}
			if _, held := os.LookupEnv(ref); held {
				what := "which the nats container's env does not declare, and this process's environment holds, so the parse would read the operator's value for the pod's"
				if spec.envFrom {
					what += " (the container also takes envFrom, whose names the reader does not list)"
				}
				return nil, "", nil, unknownf(StepPreflight, nil, "the render %s/%s references $%s in %s, %s", r.Namespace, r.ConfigMapName, ref, name, what)
			}
		}
	}
	file := filepath.Join(dir, r.ConfigFile)
	var unresolved []string
	set := map[string]bool{}
	for {
		m, err := conf.ParseFileWithChecks(file)
		if err == nil {
			parsed, err := plainRender(m, dir, r)
			if err != nil {
				return nil, "", nil, err
			}
			digest, err := configDigest(parsed)
			if err != nil {
				return nil, "", nil, unknownf(StepPreflight, err, "digest the render %s/%s as %s reads it", r.Namespace, r.ConfigMapName, pod)
			}
			sort.Strings(unresolved)
			return parsed, digest, unresolved, nil
		}
		match := missingVariable.FindStringSubmatch(err.Error())
		if match == nil {
			return nil, "", nil, unknownf(StepPreflight, err, "parse the render %s/%s as %s reads it", r.Namespace, r.ConfigMapName, pod)
		}
		name := match[1]
		value, declared := env[name]
		if !declared || set[name] {
			what := "which the nats container's env does not declare"
			if spec.envFrom {
				what += " (it also takes envFrom, whose names the reader does not list)"
			}
			return nil, "", nil, unknownf(StepPreflight, err, "the render %s/%s references $%s, %s", r.Namespace, r.ConfigMapName, name, what)
		}
		set[name] = true
		if value.known {
			if inc, found := firstInclude(value.value); found {
				what := "an include of " + quotedPath(inc.path)
				if !inc.read {
					what = "an include whose quoted path does not close"
				}
				return nil, "", nil, unknownf(StepPreflight, nil, "the nats container's env gives $%s, which the render %s/%s references, a value for %s that holds %s: nats-server's parser reads a variable's value as configuration, so the parse would open an include in it relative to this process's working directory, outside the ConfigMap", name, r.Namespace, r.ConfigMapName, pod, what)
			}
			if refs := variableReferences(value.value); len(refs) > 0 {
				return nil, "", nil, unknownf(StepPreflight, nil, "the nats container's env gives $%s, which the render %s/%s references, a value for %s that references the variable %q: nats-server's parser reads a variable's value as configuration, so the parse would read that variable from this process's environment", name, r.Namespace, r.ConfigMapName, pod, refs[0])
			}
			_ = os.Setenv(name, value.value)
			continue
		}
		_ = os.Setenv(name, `"writerhold-unresolved-`+name+`"`)
		unresolved = append(unresolved, "$"+name+" ("+value.source+")")
	}
}

// bcryptVariable begins a reference nats-server's conf parser reads as a bcrypt hash, not a
// variable (conf/parse.go lookupVariable's bcryptPrefix).
const bcryptVariable = "2a$"

// variableReferences are the names text references as variables, as nats-server's conf lexer
// reads one (conf/lex.go isVariable): an unquoted value that begins with $, the name running to
// the value's end. A $ inside a quoted string, a comment (# or //, from a token's start to the line's
// end) or a raw block (from a token's opening `(` to a `)` alone on its line) is no reference, and
// neither is a bcrypt hash ($2a$…). A key that begins with $ reads as a reference too, which can
// only make a render UNKNOWN, never pass one.
func variableReferences(text string) []string {
	var refs []string
	boundary := func(c byte) bool { return strings.IndexByte(" \t\r\n,;:=[]{}", c) >= 0 }
	for i := 0; i < len(text); i++ {
		if i > 0 && !boundary(text[i-1]) {
			continue
		}
		switch c := text[i]; {
		case c == '#', c == '/' && strings.HasPrefix(text[i:], "//"):
			if end := strings.IndexByte(text[i:], '\n'); end >= 0 {
				i += end
			} else {
				i = len(text)
			}
		case c == '"' || c == '\'':
			for i++; i < len(text) && text[i] != c; i++ {
				if c == '"' && text[i] == '\\' {
					i++
				}
			}
		case c == '(':
			if end := strings.Index(text[i:], "\n)"); end >= 0 {
				i += end + 1
			} else {
				i = len(text)
			}
		case c == '$':
			end := i + 1
			for end < len(text) && !boundary(text[end]) && text[end] != '#' {
				end++
			}
			if name := text[i+1 : end]; name != "" && !strings.HasPrefix(name, bcryptVariable) {
				refs = append(refs, name)
			}
			i = end - 1
		}
	}
	return refs
}

// checkIncludes refuses, before any file is written or parsed, a render whose files hold an
// include whose path is not exactly a key of r.Files: a ConfigMap key holds no `/` (Kubernetes
// validates it, and readRender refuses one that does), so conf.ParseFileWithChecks, which joins
// an include's path to the directory of the file that holds it, opens from a file of the
// ConfigMap no file but the ConfigMap's own. The parse also reads as configuration the value of
// each variable it sets from the nats container's env, with no file around it, and parsePod
// refuses a value that holds an include or a variable reference before it sets it. Between the two
// guards the parse opens no file but the ConfigMap's own. It reads as an include every place
// nats-server v2.15.1's lexer could take one (includePaths), in a comment or a string too, so it
// reads more includes than the lexer and never fewer, and it refuses an include whose path it
// cannot read as the lexer does, a quoted one whose quote does not close. It stops at the first
// include it refuses and reads no path after it, so its scan is linear in the files' length: the
// read of each path it admits runs no further than a key, its quotes and the blanks before it. It
// also refuses a file that includes itself, directly or through other files of the ConfigMap: the
// parser follows includes with no check for a cycle, so one would recurse until the operator's run
// ran out of stack. And it refuses a file included from more than one place, counting every
// include of every file of the ConfigMap: the parser parses a file again at each include of it
// (v2.15.1 conf/parse.go:413-417), so files each including the next twice would double the parse
// at each level.
func checkIncludes(r *Render) error {
	includes := map[string][]string{}
	for _, name := range sortedKeys(r.Files) {
		for inc := range includePaths(r.Files[name]) {
			if !inc.read {
				return unknownf(StepPreflight, nil, "the render %s/%s's %q holds an include whose quoted path does not close", r.Namespace, r.ConfigMapName, name)
			}
			if _, ok := r.Files[inc.path]; !ok {
				return unknownf(StepPreflight, nil, "the render %s/%s includes %s, which is not a file of the ConfigMap", r.Namespace, r.ConfigMapName, quotedPath(inc.path))
			}
			includes[name] = append(includes[name], inc.path)
		}
	}
	const (
		reading = 1
		read    = 2
	)
	state := map[string]int{}
	var visit func(name string) error
	visit = func(name string) error {
		switch state[name] {
		case reading:
			return unknownf(StepPreflight, nil, "the render %s/%s's %q includes itself, through its includes", r.Namespace, r.ConfigMapName, name)
		case read:
			return nil
		}
		state[name] = reading
		for _, next := range includes[name] {
			if err := visit(next); err != nil {
				return err
			}
		}
		state[name] = read
		return nil
	}
	for _, name := range sortedKeys(r.Files) {
		if err := visit(name); err != nil {
			return err
		}
	}
	included := map[string]bool{}
	for _, name := range sortedKeys(r.Files) {
		for _, file := range includes[name] {
			if included[file] {
				return unknownf(StepPreflight, nil, "the render %s/%s includes %q from more than one place, and nats-server's parser parses a file again at each include of it", r.Namespace, r.ConfigMapName, file)
			}
			included[file] = true
		}
	}
	return nil
}

// includeKeyword is the key nats-server's lexer reads as an include once strings.ToLower lowers it
// (v2.15.1 conf/lex.go keyCheckKeyword).
const includeKeyword = "include"

// includePath is the path of one include as nats-server's lexer reads it, and read false for a
// quoted path whose quote does not close.
type includePath struct {
	path string
	read bool
}

// firstInclude is the first include text holds (includePaths), and found false when it holds none.
// It reads no path after the first.
func firstInclude(text string) (includePath, bool) {
	next, stop := iter.Pull(includePaths(text))
	defer stop()
	return next()
}

// quotedPathLimit is the most bytes of an include's path a refusal quotes: a path that is no key
// of the ConfigMap can run to the end of its file, and the refusal names it, not prints the file.
const quotedPathLimit = 128

// quotedPath is path quoted (%q) for a refusal, cut after quotedPathLimit bytes at a rune's start,
// with the path's length in bytes after a cut one.
func quotedPath(path string) string {
	if len(path) <= quotedPathLimit {
		return fmt.Sprintf("%q", path)
	}
	cut := quotedPathLimit
	for cut > 0 && !utf8.RuneStart(path[cut]) {
		cut--
	}
	return fmt.Sprintf("%q… (%d bytes)", path[:cut], len(path))
}

// includePaths yields the path of every include text can hold, in the order text holds them, each
// read as nats-server v2.15.1's lexer reads one (conf/lex.go:478-583). The lexer takes for the
// keyword a key that strings.ToLower makes include, followed by a space as unicode.IsSpace reads
// one; here every such word counts, whatever stands before it and wherever it stands. After the
// keyword the lexer skips blanks and tabs; a path in single or double quotes runs to the next same
// quote, white space and newlines included, and any other to a newline, a blank, a tab, ';', '}',
// a single quote or the end of the text. It reads each path only once its caller has taken the
// one before it, so a caller that stops at a path reads none after it. That stop is what bounds a
// scan: each read runs to its path's end, so in text with a keyword before each of many spaces no
// path ends at, every read runs to the end of the text.
func includePaths(text string) iter.Seq[includePath] {
	return func(yield func(includePath) bool) {
		for at, r := range text {
			if unicode.IsSpace(r) && endsWithIncludeKeyword(text[:at]) && !yield(readIncludePath(text[at:])) {
				return
			}
		}
	}
}

// endsWithIncludeKeyword reports whether before ends in as many characters as includeKeyword has
// that strings.ToLower makes it: the lexer lowers a key whole, character by character, and a
// character outside ASCII can lower to an ASCII letter (İ to i).
func endsWithIncludeKeyword(before string) bool {
	start := len(before)
	for range utf8.RuneCountInString(includeKeyword) {
		if start == 0 {
			return false
		}
		_, size := utf8.DecodeLastRuneInString(before[:start])
		start -= size
	}
	return strings.ToLower(before[start:]) == includeKeyword
}

// readIncludePath reads the path of the include whose keyword after follows, after beginning with
// the space after the keyword (conf/lex.go lexIncludeStart, lexInclude, lexIncludeQuotedString,
// lexIncludeDubQuotedString and lexIncludeString).
func readIncludePath(after string) includePath {
	rest := strings.TrimLeft(after, " \t")
	if rest != "" && (rest[0] == '"' || rest[0] == '\'') {
		end := strings.IndexByte(rest[1:], rest[0])
		if end < 0 {
			return includePath{}
		}
		return includePath{path: rest[1 : 1+end], read: true}
	}
	if end := strings.IndexAny(rest, "\n\r \t;}'"); end >= 0 {
		rest = rest[:end]
	}
	return includePath{path: rest, read: true}
}

// configDigest is the digest nats-server 2.15.1 reports as /varz config_digest for a configuration
// whose parse is parsed: conf's configDigest (v2.15.1 conf/parse.go:117-125), the sha256 of
// json.NewEncoder's Encode of the parse, trailing newline included, formatted "sha256:%x". It is
// computed here because conf.ParseFileWithChecksDigest is 2.15.1's alone, and writerhold also builds
// against nats-server 2.10.29 (scripts/forced-order.sh -server 2.10.29), whose conf has no digest.
// conf's own encodes the pedantic parse, whose every value is a token, and a token encodes as its
// value (token.MarshalJSON, parse.go:148-150), so the same encoding of the unwrapped parse
// (plainValue) gives the same bytes. 2.10.29's token has no MarshalJSON, so encoding its tokens
// there would give {} for each value; the unwrapped parse gives the 2.15.1 digest under either
// version. The hub runs 2.15.1, and 2.10.29's /varz reports no config_digest.
// TestHoldTheConfigurationBinding measures it against a running server's /varz.
func configDigest(parsed map[string]any) (string, error) {
	digest := sha256.New()
	if err := json.NewEncoder(digest).Encode(parsed); err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", digest.Sum(nil)), nil
}

// resolvePodEnv is the nats container's environment as pod sees it, in the container's order:
// a literal value with Kubernetes' $(NAME) references to earlier entries expanded, and the
// fieldRefs metadata.name and metadata.namespace, are known; every other source is named, and so
// is a value that expands an entry of such a source. A later entry of a name replaces an earlier,
// as the kubelet does.
func resolvePodEnv(env []corev1.EnvVar, pod, namespace string) map[string]podEnv {
	out := map[string]podEnv{}
	for _, e := range env {
		switch from := e.ValueFrom; {
		case from == nil:
			out[e.Name] = expandEnv(e.Value, out)
		case from.FieldRef != nil && from.FieldRef.FieldPath == "metadata.name":
			out[e.Name] = podEnv{value: pod, known: true}
		case from.FieldRef != nil && from.FieldRef.FieldPath == "metadata.namespace":
			out[e.Name] = podEnv{value: namespace, known: true}
		case from.FieldRef != nil:
			out[e.Name] = podEnv{source: "fieldRef " + from.FieldRef.FieldPath}
		case from.SecretKeyRef != nil:
			out[e.Name] = podEnv{source: "secretKeyRef " + from.SecretKeyRef.Name + "/" + from.SecretKeyRef.Key}
		case from.ConfigMapKeyRef != nil:
			out[e.Name] = podEnv{source: "configMapKeyRef " + from.ConfigMapKeyRef.Name + "/" + from.ConfigMapKeyRef.Key}
		case from.ResourceFieldRef != nil:
			out[e.Name] = podEnv{source: "resourceFieldRef " + from.ResourceFieldRef.Resource}
		default:
			out[e.Name] = podEnv{source: "a valueFrom the reader does not read"}
		}
	}
	return out
}

// expandEnv expands value as the kubelet expands an env value (Kubernetes'
// third_party/forked/golang/expansion): $$ is a literal $, $(NAME) is NAME's value when an earlier
// entry declares it and stays as written otherwise, and any other $ is literal. A reference to an
// entry whose value the reader cannot know makes this one unknown too, naming it.
func expandEnv(value string, earlier map[string]podEnv) podEnv {
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '$' || i+1 == len(value) {
			b.WriteByte(value[i])
			continue
		}
		switch next := value[i+1]; {
		case next == '$':
			b.WriteByte('$')
			i++
		case next == '(':
			end := strings.IndexByte(value[i+2:], ')')
			if end < 0 {
				b.WriteString(value[i:])
				return podEnv{value: b.String(), known: true}
			}
			name := value[i+2 : i+2+end]
			ref, ok := earlier[name]
			switch {
			case !ok:
				b.WriteString("$(" + name + ")")
			case !ref.known:
				return podEnv{source: "$(" + name + ") of " + ref.source}
			default:
				b.WriteString(ref.value)
			}
			i += 2 + end
		default:
			b.WriteByte('$')
		}
	}
	return podEnv{value: b.String(), known: true}
}

// confToken is a value of nats-server's pedantic parse (conf.token, unexported), which carries the
// file it was read from.
type confToken interface {
	Value() any
	SourceFile() string
}

// plainRender is the parse m with its tokens unwrapped, once every value it holds was read from a
// file of the ConfigMap: an include that reaches outside the configuration directory reads, in the
// pod, a file of the image the reader cannot see, so it is UNKNOWN, naming the file.
func plainRender(m map[string]any, dir string, r *Render) (map[string]any, error) {
	allowed := map[string]bool{}
	for name := range r.Files {
		allowed[filepath.Join(dir, name)] = true
	}
	read := map[string]bool{}
	out := plainValue(m, read).(map[string]any)
	for file := range read {
		if !allowed[file] {
			rel, err := filepath.Rel(dir, file)
			if err != nil {
				rel = file
			}
			return nil, unknownf(StepPreflight, nil, "the render %s/%s includes %q, which is not a file of the ConfigMap", r.Namespace, r.ConfigMapName, rel)
		}
	}
	return out, nil
}

func plainValue(v any, read map[string]bool) any {
	if tk, ok := v.(confToken); ok {
		if tk.SourceFile() != "" {
			read[tk.SourceFile()] = true
		}
		v = tk.Value()
	}
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = plainValue(e, read)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = plainValue(e, read)
		}
		return out
	default:
		return x
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
