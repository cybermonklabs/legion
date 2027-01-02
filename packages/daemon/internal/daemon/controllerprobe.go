package daemon

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

//go:embed probe.mjs
var pluginLoadProbe []byte

const (
	loadedMarker     = "LEGION_PLUGIN_LOADED=yes"
	notLoadedMarker  = "LEGION_PLUGIN_LOADED=no"
	loadedFromMarker = "LEGION_PLUGIN_LOADED_FROM="
	speaksMarker     = "LEGION_PLUGIN_ENVOY_INTERFACE="
	envoyMarker      = "LEGION_ENVOY_INTERFACE="
	envoyNone        = "none"
	envoyFromMarker  = "LEGION_ENVOY_LOADED_FROM="
	legacyFromMarker = "LEGION_LEGACY_PLUGIN_LOADED_FROM="
	pluginPackage    = runtime.PiLegionPackage
	envoyPackage     = runtime.PiEnvoyPackage
	legacyPackage    = runtime.PluginScope + "/pi-legion-envoy"
)

// ControllerProbe asks the Oh My Pi that a person's controller runs in whether it loads the two plugins
// that carry the controller's commands.
type ControllerProbe struct {
	Omp      string
	Prefix   []string
	Env      map[string]string
	WorkDir  string
	Stdin    io.Reader
	Stderr   io.Writer
	Contract int
	Log      *slog.Logger
}

var controllerProbeRetry = bootprobe.Retry{Initial: 2 * time.Second, Max: 10 * time.Second, Attempts: 3}

func ProbeController(ctx context.Context, p ControllerProbe) error {
	g := ompGate{
		env: p.Env, workDir: p.WorkDir, invocation: p.Omp, prefix: p.Prefix, timeout: defaultProbeTimeout,
		retry: controllerProbeRetry, stdin: p.Stdin, echo: p.Stderr,
		name: "controller probe", log: p.Log,
	}
	shown := omplaunch.WithPrefixShown(p.Prefix, p.Omp)
	runs := p.Omp
	if len(p.Prefix) > 0 {
		runs = "<your omp_launch_prefix> " + p.Omp
	}
	words := controllerWords{
		where: fmt.Sprintf("Oh My Pi, launched as the controller launches it (%q, in %s),", shown, p.WorkDir),
		check: fmt.Sprintf("`cd %s && %s plugin", shellprefix.Word(p.WorkDir), runs),
	}
	dir, probe, err := g.writeProbe("legion-plugin-probe-", pluginLoadProbe)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var from string
	err = bootprobe.Run(ctx, "pi-legion load", g.retry, g.log, func(ctx context.Context) bootprobe.Outcome {
		r, err := g.run(ctx, `exec `+omplaunch.WithPrefix(p.Prefix, p.Omp)+` models --extension "$1" --json >/dev/null`, probe)
		if err != nil {
			return bootprobe.Outcome{Refusal: fmt.Errorf("%s: run the pi-legion load probe: %w", g.label(), err)}
		}
		answeredNo := strings.Contains(r.output, notLoadedMarker)
		loaded := strings.Contains(r.output, loadedMarker)
		switch {
		case r.timedOut && !answeredNo:
			return bootprobe.Outcome{Detail: r.killed(shown, g.timeout)}
		case r.exit == 0 && loaded:
			if from, err = words.judge(readLoadAnswer(r.output)); err != nil {
				return bootprobe.Outcome{Refusal: err}
			}
			return bootprobe.Outcome{Passed: true}
		case r.exit != 0 && loaded:
			return bootprobe.Outcome{Detail: r.tail}
		case r.exit != 0 && !answeredNo:
			return bootprobe.Outcome{Refusal: errors.New(r.quoting(fmt.Sprintf("OMP launch probe failed (%s) for launch command %q", r.end, shown)))}
		}
		return bootprobe.Outcome{Refusal: words.notLoaded()}
	})
	if err != nil {
		return err
	}
	return checkDeclaredContract(from, p.Contract)
}

// controllerWords name the controller's Oh My Pi, and the command that shows its plugins, in a refusal.
type controllerWords struct{ where, check string }

func (c controllerWords) notLoaded() error {
	return fmt.Errorf("%s did not load pi-legion (not installed, disabled, or unregistered). Install the %s release built from this daemon's commit into the Oh My Pi the controller runs, and check it with %s list` under the controller's environment: a .env or a project plugin root there applies",
		c.where, pluginPackage, c.check)
}

// judge returns the manifest of the pi-legion that loaded.
func (c controllerWords) judge(answer loadAnswer) (string, error) {
	if answer.legacyFrom != "" {
		return "", fmt.Errorf("%s loaded %s from %s beside pi-legion. Run %s uninstall %s` under the controller's environment",
			c.where, legacyPackage, answer.legacyFrom, c.check, legacyPackage)
	}
	if answer.envoy == envoyNone {
		return "", fmt.Errorf("%s loaded pi-legion but no pi-envoy. Install the %s release built from this daemon's commit into the Oh My Pi the controller runs, and check it with %s list`",
			c.where, envoyPackage, c.check)
	}
	expected, err := strconv.Atoi(answer.speaks)
	if err != nil {
		return "", fmt.Errorf("the load probe answered %q on the Envoy plugin interface pi-legion speaks, which the gate cannot read", speaksMarker+answer.speaks)
	}
	found, err := strconv.Atoi(answer.envoy)
	if err != nil {
		return "", fmt.Errorf("the load probe answered %q on the Envoy plugin interface pi-envoy publishes, which the gate cannot read", envoyMarker+answer.envoy)
	}
	if found != expected {
		return "", fmt.Errorf("%s loaded pi-envoy from %s, which publishes plugin interface %d, and a pi-legion that speaks %d. Install both releases built from this daemon's commit into the Oh My Pi the controller runs, and check them with %s list`",
			c.where, answer.envoyFrom, found, expected, c.check)
	}
	if _, err := loadedManifest(answer.envoyFrom, envoyPackage); err != nil {
		return "", err
	}
	return loadedManifest(answer.legion, pluginPackage)
}

type loadAnswer struct{ legion, speaks, envoy, envoyFrom, legacyFrom string }

func readLoadAnswer(output string) loadAnswer {
	var answer loadAnswer
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		for _, field := range [...]struct {
			marker string
			into   *string
		}{
			{loadedFromMarker, &answer.legion}, {speaksMarker, &answer.speaks}, {envoyMarker, &answer.envoy},
			{envoyFromMarker, &answer.envoyFrom}, {legacyFromMarker, &answer.legacyFrom},
		} {
			if rest, ok := strings.CutPrefix(line, field.marker); ok {
				*field.into = rest
			}
		}
	}
	return answer
}

func loadedManifest(location, pkg string) (string, error) {
	parsed, err := url.Parse(location)
	if err != nil || parsed.Scheme != "file" || parsed.Path == "" {
		return "", fmt.Errorf("the load probe reported %s loaded from %q, which is not a file the gate can hold to a manifest", pkg, location)
	}
	owner, err := owningManifest(parsed.Path, pkg)
	if err != nil {
		return "", fmt.Errorf("%s loads from %s, and the gate cannot hold it to a manifest: %w", pkg, parsed.Path, err)
	}
	return owner, nil
}

func owningManifest(file, pkg string) (string, error) {
	for dir := filepath.Dir(file); ; {
		candidate := filepath.Join(dir, "package.json")
		if raw, err := os.ReadFile(candidate); err == nil {
			var manifest struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(raw, &manifest) == nil && manifest.Name == pkg {
				return filepath.EvalSymlinks(candidate)
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no %s package.json above %s", pkg, file)
		}
		dir = parent
	}
}

// checkDeclaredContract holds the number that pi-legion's manifest declares to this daemon's.
func checkDeclaredContract(manifest string, contract int) error {
	remedy := fmt.Sprintf("Install the %s release built from this daemon's commit into the Oh My Pi installation it loaded from.", pluginPackage)
	raw, err := os.ReadFile(manifest)
	var parsed any
	if err == nil {
		err = json.Unmarshal(raw, &parsed)
	}
	if err != nil {
		return fmt.Errorf("pi-legion manifest at %s could not be read (%v); this daemon requires a plugin speaking daemon API contract %d. %s",
			manifest, err, contract, remedy)
	}
	record, _ := parsed.(map[string]any)
	legion, _ := record["legion"].(map[string]any)
	declared, present := legion["daemonApiVersion"]
	if number, ok := declared.(float64); ok && number == float64(contract) {
		return nil
	}
	version, ok := record["version"].(string)
	if !ok {
		version = "unknown"
	}
	spoken := "none"
	if present {
		encoded, _ := json.Marshal(declared)
		spoken = string(encoded)
	}
	return fmt.Errorf("pi-legion at %s (package %s) speaks daemon API contract %s; this daemon requires %d. %s",
		manifest, version, spoken, contract, remedy)
}
