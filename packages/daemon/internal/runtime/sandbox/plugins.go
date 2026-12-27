package sandbox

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

func pluginGenDir(stateHome string, generation uint64) string {
	return pluginsRoot(stateHome) + "/" + shimwire.GenerationDir(generation)
}

func pluginRoots(genDir string) (envoy, legion string) {
	return genDir + "/node_modules/@sjawhar/pi-envoy", genDir + "/node_modules/@sjawhar/pi-legion"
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

func installLockWait(boot time.Duration, intervals int) int {
	return max(int(runtime.RegistrationDeadline(boot, intervals, 0)/3/time.Second), 1)
}

func installBlock(stateHome string, generation uint64, plugins *runtime.PluginInstall, lockWait int) string {
	root, genDir := pluginsRoot(stateHome), pluginGenDir(stateHome, generation)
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

func claudeCodeRoot(stateHome string) string {
	return stateHome + "/legion-claude-code"
}

func claudeCodeGenDir(stateHome string, generation uint64) string {
	return claudeCodeRoot(stateHome) + "/" + shimwire.GenerationDir(generation)
}

func claudeCodeBinary(stateHome string, generation uint64) string {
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
		shellprefix.Literal(claudeCodeBinary(stateHome, generation)),
	)
}

func startScript(stateHome string, generation uint64, plugins *runtime.PluginInstall, claudeDir string, lockWait int) string {
	script := "set -eu\n"
	if claudeDir != "" {
		script += "mkdir -p -- " + shellprefix.Literal(claudeDir) + "\n"
		script += claudeCodeBlock(stateHome, generation, lockWait)
	}
	if plugins != nil {
		script += installBlock(stateHome, generation, plugins, lockWait)
	}
	return script + setupBlock + "exec \"$@\"\n"
}

func startArgv(stateHome string, generation uint64, plugins *runtime.PluginInstall, claudeDir string, setup, agent []string, lockWait int) []string {
	if plugins == nil && claudeDir == "" && len(setup) == 0 {
		return agent
	}
	argv := []string{"/bin/sh", "-c", startScript(stateHome, generation, plugins, claudeDir, lockWait), startName, strconv.Itoa(len(setup))}
	return append(append(argv, setup...), agent...)
}

func selectedHarnessArgv(stateHome string, generation uint64, plugins *runtime.PluginInstall, claudeDir string, setup, agent []string, lockWait int) []string {
	const runtime = "/opt/legion/bin/harness-runtime"
	script := "set -eu\n"
	var selectOmp string
	if claudeDir == "" {
		script += runtime + " omp --path >/dev/null\n"
		selectOmp = "if [ \"${LEGION_HARNESS_RECORDED_OMP:-}\" != 1 ]; then\n" +
			"  shift\n  set -- /opt/legion/lib/omp-runtime \"$@\"\nfi\n"
	} else {
		executable := shellprefix.Literal(claudeCodeBinary(stateHome, generation))
		script += "selected=$(" + runtime + " claude --path)\n" +
			"mkdir -p -- " + shellprefix.Literal(claudeDir) + " " + shellprefix.Literal(claudeCodeGenDir(stateHome, generation)) + "\n" +
			"ln -sfn -- \"$selected\" " + executable + "\n" +
			"export DISABLE_AUTOUPDATER=1\n"
	}
	if plugins != nil {
		script += installBlock(stateHome, generation, plugins, lockWait)
	}
	argv := []string{"/bin/sh", "-c", script + setupBlock + selectOmp + "exec \"$@\"\n", startName, strconv.Itoa(len(setup))}
	return append(append(argv, setup...), agent...)
}
