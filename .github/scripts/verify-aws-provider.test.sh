#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
mode=${1:-synthetic}
[ "$#" -le 1 ] || { echo 'usage: verify-aws-provider.test.sh [synthetic|native]' >&2; exit 2; }
case $mode in
  native)
    work=$(mktemp -d)
    trap 'rm -rf "$work"' EXIT
    mkdir -p "$work/.github/scripts" "$work/packages/envoy/infra/aws-provider"
    cp "$script_dir/verify-aws-provider.sh" "$script_dir/release-push.sh" "$work/.github/scripts/"
    native_git_dir=$(git -C "$script_dir/../.." rev-parse --absolute-git-dir)
    ln -s "$native_git_dir" "$work/.git"
    cat > "$work/packages/envoy/infra/aws-provider/build.sh" <<'PROVIDER'
#!/usr/bin/env bash
set -euo pipefail
[ "$#" = 7 ] && [ "$1" = verify ] && [ "$2" = --work-dir ] &&
  [ "$4" = --source-archive ] && [ "$6" = --archive ] || exit 64
if [ -n "${SSH_AUTH_SOCK+x}" ]; then
  echo '::error::native marker provider received SSH_AUTH_SOCK' >&2
  exit 1
fi
printf 'native marker provider: SSH_AUTH_SOCK is unset; fixed verify data flags received\n'
printf 'executed\n' > "$3/provider-ran"
PROVIDER
    echo 'native production preparation: unchanged wrapper and complete guard; actual HOME, Git, environment and OS tools'
    mkdir "$work/provider"
    "$BASH" "$work/.github/scripts/verify-aws-provider.sh" --work-dir "$work/provider" \
      --source-archive "$work/source.tar.gz" --archive "$work/provider.tar.gz"
    [ -f "$work/provider/provider-ran" ] || { echo '::error::native marker provider did not run' >&2; exit 1; }
    echo 'PASS: prepared-runner marker only; not untouched-runner or release/schema verification evidence'
    exit 0
    ;;
  synthetic) ;;
  *) echo 'usage: verify-aws-provider.test.sh [synthetic|native]' >&2; exit 2 ;;
esac

python3 - "$script_dir" "$BASH" <<'PY'
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

source = Path(sys.argv[1])
bash = sys.argv[2]
git = shutil.which("git")
if git is None:
    sys.exit("git is required")
wrapper = (source / "verify-aws-provider.sh").read_text()
if wrapper.count("/usr/bin/ssh-add") != 1:
    sys.exit("synthetic backend substitution requires exactly one /usr/bin/ssh-add invocation")
cases = 0


def require(condition, message, result=None):
    if not condition:
        detail = "" if result is None else f"\nexit={result.returncode}\n{result.stdout}{result.stderr}"
        sys.exit(message + detail)


with tempfile.TemporaryDirectory(prefix="provider-boundary-") as temporary:
    base = Path(temporary)

    def fixture(label, platform="Darwin", helper="osxkeychain", mutation="", verify_status=0):
        root = base / label
        scripts = root / ".github/scripts"
        provider = root / "packages/envoy/infra/aws-provider/build.sh"
        binary = root / "bin"
        scripts.mkdir(parents=True)
        provider.parent.mkdir(parents=True)
        binary.mkdir()
        (root / "home").mkdir()
        (root / "provider").mkdir()
        (root / "startup").write_text("")
        (scripts / "verify-aws-provider.sh").write_text(
            wrapper.replace("/usr/bin/ssh-add", str(binary / "ssh-add")))
        shutil.copyfile(source / "release-push.sh", scripts / "release-push.sh")
        env = {
            "PATH": f"{binary}:{os.environ['PATH']}", "HOME": str(root / "home"),
            "GIT_CONFIG_SYSTEM": str(root / "system.gitconfig"),
            "GIT_CONFIG_GLOBAL": str(root / "home/.gitconfig"),
            "FIXTURE_ROOT": str(root), "FIXTURE_GIT": git, "FIXTURE_OS": platform,
            "BASH_ENV": str(root / "startup"),
        }
        subprocess.run([git, "init", "-q", str(root)], env=env, check=True, capture_output=True)
        if helper is not None:
            for value in (helper if isinstance(helper, tuple) else (helper,)):
                subprocess.run([git, "config", "--system", "--add", "credential.helper", value],
                               env=env, check=True, capture_output=True)
        (root / "endpoint").touch()
        if platform == "Darwin":
            env["SSH_AUTH_SOCK"] = str(root / "endpoint")
        tools = {
            "uname": '''[ "$#" = 1 ] && [ "$1" = -s ] || exit 64
printf '%s\\n' "$FIXTURE_OS"
''',
            "id": '''[ "$#" = 1 ] && [ "$1" = -u ] || exit 64
printf '501\\n'
''',
            "sudo": '''printf 'sudo\\n' >> "$FIXTURE_ROOT/events"
[ "$#" = 7 ] && [ "$1" = -n ] && [ "$3" = config ] && [ "$4" = --system ] &&
  [ "$5" = --unset-all ] && [ "$6" = credential.helper ] && [ "$7" = '^osxkeychain$' ] || exit 64
[ ! -f "$FIXTURE_ROOT/sudo-fail" ] || exit 77
shift
exec "$@"
''',
            "launchctl": '''[ "$#" = 2 ] && [ "$2" = gui/501/com.openssh.ssh-agent ] || exit 64
printf 'launchctl-%s\\n' "$1" >> "$FIXTURE_ROOT/events"
case $1 in
  disable) [ ! -f "$FIXTURE_ROOT/disable-fail" ] ;;
  bootout)
    [ ! -f "$FIXTURE_ROOT/bootout-fail" ] || exit 77
    touch "$FIXTURE_ROOT/booted"
    [ -f "$FIXTURE_ROOT/keep-endpoint" ] || rm "$FIXTURE_ROOT/endpoint"
    ;;
  print) [ -f "$FIXTURE_ROOT/service-loaded" ] || [ ! -f "$FIXTURE_ROOT/booted" ] ;;
  *) exit 64 ;;
esac
''',
            "git": '''case "$*" in
  'config --system --get-all credential.helper')
    printf 'system-read\\n' >> "$FIXTURE_ROOT/events"
    [ ! -f "$FIXTURE_ROOT/system-read-fail" ] || exit 77
    ;;
  'config --show-origin --name-only --get-regexp credential|insteadof|sshcommand|extraheader')
    printf 'guard\\n' >> "$FIXTURE_ROOT/events"
    [ ! -f "$FIXTURE_ROOT/guard-read-fail" ] || exit 77
    ;;
  'config --system --unset-all credential.helper ^osxkeychain$') ;;
  *) exit 64 ;;
esac
exec "$FIXTURE_GIT" "$@"
''',
        }
        for name, body in tools.items():
            path = binary / name
            path.write_text(f"#!{bash}\nset -euo pipefail\n" + body)
            path.chmod(0o755)
        ssh_add = binary / "ssh-add"
        ssh_add.write_text(f"#!{sys.executable}\n" + '''import os
from pathlib import Path
import sys

root = Path(os.environ["FIXTURE_ROOT"])
if sys.argv[1:] != ["-l"] or os.environ.get("SSH_AUTH_SOCK") != str(root / "endpoint"):
    sys.exit(64)
with (root / "events").open("a") as events:
    events.write("ssh-probe\\n")
status = root / "contact-status"
sys.exit(int(status.read_text()) if status.is_file() else 2)
''')
        ssh_add.chmod(0o755)
        provider.write_text(f'''#!{bash}
set -euo pipefail
[ "$#" = 7 ] && [ "$1" = verify ] && [ "$2" = --work-dir ] &&
  [ "$3" = "$FIXTURE_ROOT/provider" ] && [ "$4" = --source-archive ] &&
  [ "$5" = "$FIXTURE_ROOT/source.tar.gz" ] && [ "$6" = --archive ] &&
  [ "$7" = "$FIXTURE_ROOT/provider.tar.gz" ] || exit 64
[ -z "${{SSH_AUTH_SOCK+x}}" ] || exit 65
printf 'provider\\n' >> "$FIXTURE_ROOT/events"
{mutation}
exit {verify_status}
''')
        return root, env

    def run(label, platform="Darwin", helper="osxkeychain", mutation="", verify_status=0,
            expected=0, provider=True, controls=(), environ=None, arguments=None):
        global cases
        cases += 1
        root, env = fixture(label, platform, helper, mutation, verify_status)
        for name, value in controls:
            (root / name).write_text(value)
        if environ:
            env.update(environ(root))
        args = ["--work-dir", str(root / "provider"), "--source-archive", str(root / "source.tar.gz"),
                "--archive", str(root / "provider.tar.gz")]
        if arguments is not None:
            args = arguments(args)
        result = subprocess.run([bash, str(root / ".github/scripts/verify-aws-provider.sh"), *args],
                                cwd=root, env=env, capture_output=True, text=True)
        events = (root / "events").read_text().splitlines() if (root / "events").exists() else []
        require(result.returncode == expected, label + ": wrong exit", result)
        require(("provider" in events) == provider, label + ": wrong provider execution", result)
        require(str(root / "endpoint") not in result.stdout + result.stderr,
                label + ": endpoint leaked", result)
        require("credential-value-marker" not in result.stdout + result.stderr,
                label + ": credential value leaked", result)
        if provider:
            require(events.count("guard") == 2, label + ": both complete guards must run", result)
            require(events.index("guard") < events.index("provider") < len(events) - 1 - events[::-1].index("guard"),
                    label + ": wrong precheck/provider/final-check order", result)
        else:
            require("provider" not in events, label + ": preparation/precheck did not block provider", result)
        if platform == "Darwin" and provider:
            require(events.count("launchctl-disable") == 1 and events.count("launchctl-bootout") == 1,
                    label + ": cleanup repeated or absent", result)
            require(events.index("launchctl-bootout") < events.index("ssh-probe") < events.index("guard"),
                    label + ": teardown proof must precede guard", result)
            require(events.count("ssh-probe") == 2, label + ": original endpoint not checked twice", result)
        if platform == "Linux":
            require(not any(event == "sudo" or event.startswith("launchctl-") or event == "ssh-probe"
                            for event in events), label + ": Linux mutated OS state", result)
        print(f"PASS: {label}")
        return root, env, result, events

    run("darwin-prepares-checks-verifies-checks")
    run("darwin-stock-helper-already-absent", helper=None)
    run("darwin-refuses-unexpected-helper", helper="credential-value-marker", expected=1, provider=False)
    run("darwin-refuses-empty-helper", helper="", expected=1, provider=False)
    run("darwin-refuses-helper-with-newline", helper="osxkeychain\n", expected=1, provider=False)
    run("darwin-refuses-multiple-helpers", helper=("osxkeychain", ""), expected=1, provider=False)
    run("darwin-system-read-failure", expected=1, provider=False, controls=(("system-read-fail", ""),))
    run("darwin-system-mutation-failure", expected=1, provider=False, controls=(("sudo-fail", ""),))
    for operation in ("disable", "bootout"):
        run(f"darwin-{operation}-failure", expected=1, provider=False, controls=((f"{operation}-fail", ""),))
    run("darwin-missing-original-endpoint", expected=1, provider=False,
        environ=lambda root: {"SSH_AUTH_SOCK": ""})
    for status in (0, 1, 77):
        run(f"darwin-contact-exit-{status}-refuses", expected=1, provider=False,
            controls=(("contact-status", str(status)),))
    root, _, _, _ = run("darwin-stale-original-path-is-not-a-live-agent",
        controls=(("keep-endpoint", ""),))
    require(os.path.lexists(root / "endpoint"), "preparation removed the stale pathname")
    run("darwin-loaded-service-refuses", expected=1, provider=False, controls=(("service-loaded", ""),))
    run("precheck-read-failure-blocks-provider", expected=1, provider=False, controls=(("guard-read-fail", ""),))
    run("precheck-key-blocks-provider", expected=1, provider=False,
        environ=lambda root: {"DEPLOY_KEY": "credential-value-marker"})
    run("verification-exit-preserved", verify_status=23, expected=23)
    for platform in ("Darwin", "Linux"):
        for variable in ("SSH_AUTH_SOCK", "DEPLOY_KEY", "GIT_SSH_COMMAND", "ACTIONS_ID_TOKEN_REQUEST_URL",
                         "ACTIONS_ID_TOKEN_REQUEST_TOKEN"):
            root, _, _, _ = run(f"{platform.lower()}-final-{variable.lower()}-refuses", platform=platform,
                helper="osxkeychain" if platform == "Darwin" else None, expected=1,
                mutation=f'''printf 'export {variable}=credential-value-marker\\n' > "$FIXTURE_ROOT/startup"''')
            require("credential-value-marker" in (root / "startup").read_text(), "final environment was cleaned")
        for config in ("credential.helper", "core.sshCommand", "http.extraheader", "url.example.insteadOf"):
            root, env, _, _ = run(f"{platform.lower()}-final-{config}-refuses", platform=platform,
                helper="osxkeychain" if platform == "Darwin" else None, expected=1,
                mutation=f'''"$FIXTURE_GIT" config {config} credential-value-marker''')
            check = subprocess.run([git, "config", "--get", config], cwd=root, env=env,
                                   capture_output=True, text=True)
            require(check.returncode == 0 and check.stdout.strip() == "credential-value-marker",
                    "final configuration was cleaned")
    for mutation, marker in (("touch \"$FIXTURE_ROOT/endpoint\"", "file"),
                             ("ln -s missing \"$FIXTURE_ROOT/endpoint\"", "symlink")):
        root, _, _, _ = run(f"final-stale-original-{marker}-is-not-cleaned", mutation=mutation)
        require(os.path.lexists(root / "endpoint"), "final original pathname was cleaned")
    for mutation, marker in (("printf '0\\n' > \"$FIXTURE_ROOT/contact-status\"", "agent-with-identities"),
                             ("printf '1\\n' > \"$FIXTURE_ROOT/contact-status\"", "agent-without-identities"),
                             ("touch \"$FIXTURE_ROOT/service-loaded\"", "loaded-service")):
        run(f"final-original-{marker}-refuses-without-cleanup", expected=1, mutation=mutation)
    run("final-failure-overrides-verification-exit", expected=1, verify_status=23,
        mutation='touch "$FIXTURE_ROOT/service-loaded"')
    run("linux-clean-no-os-mutations", platform="Linux", helper=None)
    run("linux-system-helper-not-removed", platform="Linux", expected=1, provider=False)
    run("linux-empty-ssh-env-not-unset", platform="Linux", helper=None, expected=1, provider=False,
        environ=lambda root: {"SSH_AUTH_SOCK": ""})
    for label, args in (("arbitrary-command", lambda a: ["bash", "-c", "true"]),
                        ("unknown-flag", lambda a: a + ["--command", "true"]),
                        ("missing-value", lambda a: a[:-1]),
                        ("missing-flag", lambda a: a[:-2]),
                        ("duplicate-flag", lambda a: a + a[:2]),
                        ("empty-value", lambda a: [a[0], "", *a[2:]])):
        run(label, expected=2, provider=False, arguments=args)
print(f"PASS: {cases} synthetic provider-boundary cases; actual wrapper and full no-credential helper")
PY
