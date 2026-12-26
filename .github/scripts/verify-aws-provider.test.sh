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
    if [ -f "$FIXTURE_ROOT/guard-read-fail" ]; then
      printf 'failed-read-output-marker\\n'
      printf 'failed-read-error-marker\\n' >&2
      exit 77
    fi
    ;;
  'config --system --unset-all credential.helper ^osxkeychain$') ;;
  *) exit 64 ;;
esac
exec "$FIXTURE_GIT" "$@"
''',
        }
        for name in ("ls", "find"):
            real = shutil.which(name)
            require(real is not None, name + " is required")
            tools[name] = f'''if [ -f "$FIXTURE_ROOT/{name}-fail" ]; then
  printf 'failed-read-output-marker\\n'
  printf 'failed-read-error-marker\\n' >&2
  exit 77
fi
exec "{real}" "$@"
'''
        real_cat = shutil.which("cat")
        require(real_cat is not None, "cat is required")
        helper_content = (scripts / "release-push.sh").read_text()
        (root / "capture-prefix").write_text(helper_content.split("\nfi\n", 1)[0] + "\nfi\n")
        tools["cat"] = f'''if [ -f "$FIXTURE_ROOT/capture-read-fail" ]; then
  "{real_cat}" "$FIXTURE_ROOT/capture-prefix"
  printf 'failed-read-error-marker\\n' >&2
  exit 77
fi
if [ -f "$FIXTURE_ROOT/capture-full-read-fail" ]; then
  "{real_cat}" "$@"
  printf 'failed-read-error-marker\\n' >&2
  exit 77
fi
exec "{real_cat}" "$@"
'''
        for name, body in tools.items():
            path = binary / name
            path.write_text("#!/bin/sh\nset -eu\n" + body)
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
[ -z "${{guard_source+x}}" ] || exit 66
printf 'provider\\n' >> "$FIXTURE_ROOT/events"
{mutation}
exit {verify_status}
''')
        return root, env

    def run(label, platform="Darwin", helper="osxkeychain", mutation="", verify_status=0,
            expected=0, provider=True, controls=(), environ=None, arguments=None, prepare=None):
        global cases
        cases += 1
        root, env = fixture(label, platform, helper, mutation, verify_status)
        for name, value in controls:
            (root / name).write_text(value)
        if environ:
            env.update(environ(root))
        if prepare:
            prepare(root, env)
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
        for marker in ("credential-name-marker", "credential-target-marker", "credential-link-marker",
                       "url-password-marker", "failed-read-output-marker", "failed-read-error-marker"):
            require(marker not in result.stdout + result.stderr, label + ": diagnostic marker leaked", result)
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
            require(events.count("launchctl-print") == 2,
                    label + ": scoped service not checked twice", result)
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
    persisted = (
        ("ssh-key-file", 'mkdir -p "$HOME/.ssh"; printf credential-value-marker > "$HOME/.ssh/credential-name-marker"',
         lambda root: (root / "home/.ssh/credential-name-marker").read_text() == "credential-value-marker"),
        ("ssh-symlink-dir", 'mkdir -p "$FIXTURE_ROOT/credential-target-marker"; printf credential-value-marker > "$FIXTURE_ROOT/credential-target-marker/credential-name-marker"; ln -s "$FIXTURE_ROOT/credential-target-marker" "$HOME/.ssh"',
         lambda root: (root / "home/.ssh").is_symlink() and (root / "credential-target-marker/credential-name-marker").is_file()),
        ("global-ssh-command", '"$FIXTURE_GIT" config --global core.sshCommand credential-value-marker',
         lambda root: "credential-value-marker" in (root / "home/.gitconfig").read_text()),
        ("url-password-insteadof", '"$FIXTURE_GIT" config url.https://user:$(printf %s url-password-marker)@example.invalid/.insteadOf https://example.invalid/',
         lambda root: "url-password-marker" in (root / ".git/config").read_text()),
        ("global-http-extraheader", '"$FIXTURE_GIT" config --global http.https://example.invalid/.extraheader credential-value-marker',
         lambda root: "credential-value-marker" in (root / "home/.gitconfig").read_text()),
    )
    for platform in ("Darwin", "Linux"):
        for state_name, mutation, remains in persisted:
            root, _, _, _ = run(f"{platform.lower()}-persisted-{state_name}-refuses", platform=platform,
                helper="osxkeychain" if platform == "Darwin" else None, expected=1, mutation=mutation)
            require(remains(root), "final persisted credential state was cleaned")
        for config in ("credential.helper", "core.sshCommand", "http.extraheader", "url.example.insteadOf"):
            root, env, _, _ = run(f"{platform.lower()}-final-{config}-refuses", platform=platform,
                helper="osxkeychain" if platform == "Darwin" else None, expected=1,
                mutation=f'''"$FIXTURE_GIT" config {config} credential-value-marker''')
            check = subprocess.run([git, "config", "--get", config], cwd=root, env=env,
                                   capture_output=True, text=True)
            require(check.returncode == 0 and check.stdout.strip() == "credential-value-marker",
                    "final configuration was cleaned")
        for replacement in ("guard", "wrapper-truncate", "wrapper", "both", "both-startup"):
            mutations = ['"$FIXTURE_GIT" config credential.helper credential-value-marker']
            if replacement in ("guard", "both", "both-startup"):
                mutations.append('printf "exit 0\\n" > "$FIXTURE_ROOT/.github/scripts/release-push.sh"')
            if replacement == "wrapper-truncate":
                mutations.append(': > "$FIXTURE_ROOT/.github/scripts/verify-aws-provider.sh"')
            if replacement in ("wrapper", "both", "both-startup"):
                mutations.append('printf "exit 0\\n" > "$FIXTURE_ROOT/.github/scripts/verify-aws-provider.sh"')
            if replacement == "both-startup":
                mutations.append('printf \'printf "startup-reloaded\\\\n" >> "$FIXTURE_ROOT/events"; exit 0\\n\' > "$FIXTURE_ROOT/startup"')
            root, _, _, events = run(f"{platform.lower()}-{replacement}-replacement-refuses",
                platform=platform, helper="osxkeychain" if platform == "Darwin" else None,
                expected=1, mutation="\n".join(mutations))
            require("credential-value-marker" in (root / ".git/config").read_text(),
                    "replacement case cleaned persisted configuration")
            require("startup-reloaded" not in events, "final guard started a new interpreter")
        run(f"{platform.lower()}-final-guard-read-failure-refuses", platform=platform,
            helper="osxkeychain" if platform == "Darwin" else None, expected=1,
            mutation='touch "$FIXTURE_ROOT/guard-read-fail"')
        for listing in ("ls", "find"):
            run(f"{platform.lower()}-final-{listing}-failure-refuses", platform=platform,
                helper="osxkeychain" if platform == "Darwin" else None, expected=1,
                mutation=f'mkdir -p "$HOME/.ssh"; touch "$HOME/.ssh/known_hosts"; touch "$FIXTURE_ROOT/{listing}-fail"')
    for variable in ("SSH_AUTH_SOCK", "DEPLOY_KEY", "GIT_SSH_COMMAND",
                     "ACTIONS_ID_TOKEN_REQUEST_URL", "ACTIONS_ID_TOKEN_REQUEST_TOKEN"):
        for value in ("credential-value-marker", ""):
            run(f"direct-{variable.lower()}-{'empty' if value == '' else 'present'}-refuses",
                platform="Linux", helper=None, expected=1, provider=False,
                environ=lambda root, variable=variable, value=value: {variable: value})
    for suffix, label, expected in ((b"\n\n\n", "trailing-newlines", 0),
                                     (b"\n\n\x00", "trailing-nul", 1),
                                     (b"\x00\n\n", "embedded-nul", 1)):
        def append_source(root, env, suffix=suffix):
            helper_path = root / ".github/scripts/release-push.sh"
            helper_path.write_bytes(helper_path.read_bytes() + suffix)
        run(f"capture-{label}", expected=expected, provider=expected == 0, prepare=append_source)
    for position in ("start", "middle", "end"):
        def insert_nul(root, env, position=position):
            helper_path = root / ".github/scripts/release-push.sh"
            content = helper_path.read_bytes()
            offset = {"start": 0, "middle": len(content) // 2, "end": len(content)}[position]
            helper_path.write_bytes(content[:offset] + b"\x00" + content[offset:])
        run(f"capture-nul-at-{position}-refuses", expected=1, provider=False, prepare=insert_nul)
    def measure_complete_capture(root, env):
        helper_path = root / ".github/scripts/release-push.sh"
        content = helper_path.read_bytes() + b"\n\n\n"
        probe = b'[ "${#guard_source}" = CAPTURE_LENGTH ] || exit 78\n'
        length = len(probe) - len(b"CAPTURE_LENGTH") + 1 + len(content)
        while True:
            actual = len(probe) - len(b"CAPTURE_LENGTH") + len(str(length)) + len(content)
            if actual == length:
                break
            length = actual
        helper_path.write_bytes(probe.replace(b"CAPTURE_LENGTH", str(length).encode()) + content)
        env["LC_ALL"] = "C"
    run("capture-preserves-complete-byte-count-including-trailing-newlines",
        prepare=measure_complete_capture)
    def directory_source(root, env):
        helper_path = root / ".github/scripts/release-push.sh"
        helper_path.unlink()
        helper_path.mkdir()
    run("capture-directory-source-refuses", expected=1, provider=False, prepare=directory_source)
    def empty_source(root, env):
        (root / ".github/scripts/release-push.sh").write_bytes(b"")
    run("capture-empty-source-refuses", expected=1, provider=False, prepare=empty_source)
    def missing_source(root, env):
        (root / ".github/scripts/release-push.sh").unlink()
    run("capture-missing-source-refuses", expected=1, provider=False, prepare=missing_source)
    run("capture-failed-partial-read-refuses", expected=1, provider=False,
        controls=(("capture-read-fail", ""),))
    run("capture-failed-complete-read-refuses", expected=1, provider=False,
        controls=(("capture-full-read-fail", ""),))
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
