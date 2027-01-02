package rolestart

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func pluginsRoot(stateHome string) string {
	return stateHome + "/legion-plugins"
}

// PluginGenDir is the directory that the start script of the generation installs the role's
// plugins into.
func PluginGenDir(stateHome string, generation uint64) string {
	return pluginsRoot(stateHome) + "/" + shimwire.GenerationDir(generation)
}

func bunSpec(pkg, source string) string {
	if strings.HasPrefix(source, "/") || hasSchemeFold(source, "http://") || hasSchemeFold(source, "https://") {
		return source
	}
	return pkg + "@" + source
}

func hasSchemeFold(source, scheme string) bool {
	return len(source) >= len(scheme) && strings.EqualFold(source[:len(scheme)], scheme)
}

const pluginCheckScript = `
const fs = require('fs');
const path = process.argv[1];
const want = Number(process.argv[2]);
let pkg;
try {
  pkg = JSON.parse(fs.readFileSync(path, 'utf8'));
} catch (e) {
  console.error('legion plugins: reading ' + path + ': ' + e.message);
  process.exit(1);
}
const got = pkg.legion && pkg.legion.daemonApiVersion;
if (typeof got !== 'number') {
  console.error('legion plugins: ' + path + ' names no legion.daemonApiVersion');
  process.exit(1);
}
if (got !== want) {
  console.error('legion plugins: @sjawhar/pi-legion@' + pkg.version + ' declares daemon API contract ' + got + '; this daemon requires ' + want);
  process.exit(1);
}
`

const startName = "legion-start"

// InstallLockWait is how many seconds an install in the start script waits for the shared cache's
// lock: a third of the registration deadline, and at least one.
func InstallLockWait(boot time.Duration, intervals int) int {
	return max(int(runtime.RegistrationDeadline(boot, intervals, 0)/3/time.Second), 1)
}

func installBlock(stateHome string, generation uint64, plugins *runtime.PluginInstall, lockWait int) string {
	root, genDir := pluginsRoot(stateHome), PluginGenDir(stateHome, generation)
	legionSpec := bunSpec(runtime.PiLegionPackage, plugins.PiLegion)
	envoySpec := bunSpec(runtime.PiEnvoyPackage, plugins.PiEnvoy)
	failMsg := fmt.Sprintf("legion plugins: installing %s and %s failed", legionSpec, envoySpec)
	return fmt.Sprintf(`(
  rm -rf -- %s/g*
  mkdir -p -- %s && cd -- %s
  cache="$BUN_INSTALL_CACHE_DIR"
  legion_install() {
    [ -d "$cache" ] || rm -f -- "$cache"
    mkdir -p -- "$cache"
    /usr/bin/flock -w %d -- "$cache" /usr/local/bin/bun add --backend=copyfile --exact %s %s
  }
  legion_install || legion_install \
    || { echo %s; exit 1; }
  node -e %s %s/node_modules/@sjawhar/pi-legion/package.json %d
) 1>&2
`,
		shellprefix.Literal(root),
		shellprefix.Literal(genDir), shellprefix.Literal(genDir),
		lockWait,
		shellprefix.Literal(legionSpec), shellprefix.Literal(envoySpec),
		shellprefix.Literal(failMsg),
		shellprefix.Literal(pluginCheckScript),
		shellprefix.Literal(genDir),
		plugins.Contract,
	)
}

const setupBlock = `n=$1
shift
if [ "$n" -gt 0 ]; then
  (
    i=0
    for word do
      if [ "$i" -eq 0 ]; then set --; fi
      [ "$i" -lt "$n" ] || break
      set -- "$@" "$word"
      i=$((i + 1))
    done
    exec "$@"
  ) </dev/null 1>&2 || {
    status=$?
    echo "legion setup: runtime.kubernetes.setup exited $status; not starting Oh My Pi" >&2
    exit "$status"
  }
  shift "$n"
fi
`

const claudeCodePin = "/opt/legion/claude-code"

func claudeCodeRoot(stateHome string) string {
	return stateHome + "/legion-claude-code"
}

func claudeCodeGenDir(stateHome string, generation uint64) string {
	return claudeCodeRoot(stateHome) + "/" + shimwire.GenerationDir(generation)
}

// ClaudeCodeBinary is the Claude Code executable that the start script of the generation installs.
func ClaudeCodeBinary(stateHome string, generation uint64) string {
	return claudeCodeGenDir(stateHome, generation) + "/claude"
}

const claudeCodePlatform = `machine=$(uname -m)
  case "$machine" in
    x86_64) platform=linux-x64 ;;
    aarch64) platform=linux-arm64 ;;
    *) printf 'legion claude-code: uname -m answered %s, and Claude Code is installed only on x86_64 and aarch64\n' "$machine"; exit 1 ;;
  esac`

const claudeCodeCheckScript = `
const fs = require('fs');
const { execFileSync } = require('child_process');
const pin = process.argv[1];
const bin = process.argv[2];
let want;
try {
  want = JSON.parse(fs.readFileSync(pin, 'utf8')).dependencies['@anthropic-ai/claude-code'];
} catch (e) {
  console.error('legion claude-code: reading the pin from ' + pin + ': ' + e.message);
  process.exit(1);
}
if (typeof want !== 'string' || want === '') {
  console.error('legion claude-code: ' + pin + ' pins no @anthropic-ai/claude-code');
  process.exit(1);
}
let got;
try {
  got = execFileSync(bin, ['--version'], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'inherit'] }).trim();
} catch (e) {
  console.error('legion claude-code: running ' + bin + ' --version: ' + e.message);
  process.exit(1);
}
if (got.split(/\s+/)[0] !== want) {
  console.error('legion claude-code: ' + bin + ' --version printed ' + JSON.stringify(got) + '; ' + pin + ' pins ' + want);
  process.exit(1);
}
`

func claudeCodeBlock(stateHome string, generation uint64, lockWait int) string {
	root, genDir := claudeCodeRoot(stateHome), claudeCodeGenDir(stateHome, generation)
	pin, lock := claudeCodePin+"/package.json", claudeCodePin+"/package-lock.json"
	failMsg := fmt.Sprintf("legion claude-code: installing the Claude Code %s pins into %s failed", lock, genDir)
	return fmt.Sprintf(`(
  rm -rf -- %s/g*
  %s
  mkdir -p -- %s
  cd -- %s
  cache="$XDG_CACHE_HOME/legion-claude-code"
  mkdir -p -- "$cache" 2>/dev/null || { rm -f -- "$cache" && mkdir -p -- "$cache"; }
  { cp -- %s %s . \
    && /usr/bin/flock -w %d -- "$cache" /usr/local/bin/npm ci --ignore-scripts --omit=dev --no-audit --no-fund --cache "$cache"; } \
    || { echo %s; exit 1; }
  node -e %s %s %s/node_modules/@anthropic-ai/claude-code-"$platform"/claude
  ln -s -- node_modules/@anthropic-ai/claude-code-"$platform"/claude %s
) 1>&2
`,
		shellprefix.Literal(root),
		claudeCodePlatform,
		shellprefix.Literal(genDir), shellprefix.Literal(genDir),
		shellprefix.Literal(pin), shellprefix.Literal(lock),
		lockWait,
		shellprefix.Literal(failMsg),
		shellprefix.Literal(claudeCodeCheckScript),
		shellprefix.Literal(pin), shellprefix.Literal(genDir),
		shellprefix.Literal(ClaudeCodeBinary(stateHome, generation)),
	)
}

func runtimeDirLines(dir string) string {
	return "mkdir -p -m 700 -- " + shellprefix.Literal(dir) + "\n" +
		"chmod 00700 -- " + shellprefix.Literal(dir) + "\n"
}

func startScript(stateHome string, generation uint64, plugins *runtime.PluginInstall, claudeDir string, lockWait int) string {
	script := "set -eu\n"
	if claudeDir != "" {
		script += "mkdir -p -- " + shellprefix.Literal(claudeDir) + "\n"
		script += runtimeDirLines(ClaudeRuntimeDir)
		script += claudeCodeBlock(stateHome, generation, lockWait)
	}
	if plugins != nil {
		script += installBlock(stateHome, generation, plugins, lockWait)
	}
	return script + setupBlock + "exec \"$@\"\n"
}

// StartArgv is the argv that starts the role's agent: the agent's own argv when there is nothing to
// install and no setup to run, else the start script with the setup's word count, the setup and the
// agent's argv as its arguments.
func StartArgv(stateHome string, generation uint64, plugins *runtime.PluginInstall, claudeDir string, setup, agent []string, lockWait int) []string {
	if plugins == nil && claudeDir == "" && len(setup) == 0 {
		return agent
	}
	argv := []string{"/bin/sh", "-c", startScript(stateHome, generation, plugins, claudeDir, lockWait), startName, strconv.Itoa(len(setup))}
	return append(append(argv, setup...), agent...)
}

// SelectedHarnessArgv starts the wrapper with a previously prepared executable.
func SelectedHarnessArgv(stateHome string, generation uint64, plugins *runtime.PluginInstall, claudeDir string, setup, agent []string, lockWait int) []string {
	script := "set -eu\n" +
		"prepared_harness_fd=${LEGION_HARNESS_PREPARED_FD:?}\n" +
		"unset LEGION_HARNESS_PREPARED_FD\n"
	if claudeDir != "" {
		script += "mkdir -p -- " + shellprefix.Literal(claudeDir) + "\n"
	}
	if plugins != nil {
		script += installBlock(stateHome, generation, plugins, lockWait)
	}
	script += setupBlock
	if claudeDir == "" {
		script += "if [ \"${LEGION_HARNESS_RECORDED_OMP:-}\" != 1 ]; then\n" +
			"  shift\n  set -- /opt/legion/lib/omp-runtime \"$@\"\nfi\n"
	}
	script += "export LEGION_HARNESS_PREPARED_FD=\"$prepared_harness_fd\"\nexec \"$@\"\n"
	argv := []string{"/bin/sh", "-c", script, startName, strconv.Itoa(len(setup))}
	return append(append(argv, setup...), agent...)
}
