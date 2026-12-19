# Host identity fixtures

What the host reads of `.github/scripts/platform-identity.sh --host` and of `.github/actions/setup-bazel/test-docker.sh start` print on each runner a job of `ci.yaml` runs on: `amd64` (`ubuntu-24.04`), `arm64` (`ubuntu-24.04-arm`) and `browser` (the browser container as `test-browser` runs it, as user 1001).
`//.github/scripts:platform_identity_test` and `//.github/actions/setup-bazel:test_docker_test` give each file to a stand-in of the command that printed it.

Each file holds a command's standard output, cut to the fields the writer reads, or, for `.status`, its exit status:

| File | Command |
| --- | --- |
| `uname.txt` | `uname -r -m` |
| `clk-tck.txt` | `getconf CLK_TCK` |
| `pid-max.txt` | `cat /proc/sys/kernel/pid_max` |
| `ptrace-scope.txt` | `cat /proc/sys/kernel/yama/ptrace_scope` |
| `id-ru.txt`, `id-u.txt`, `id-rg.txt`, `id-g.txt`, `id-G.txt` | `id -ru`, `id -u`, `id -rg`, `id -g`, `id -G` |
| `sudo-n-true.status` | `sudo -n true` |
| `apparmor-userns.txt` | `cat /proc/sys/kernel/apparmor_restrict_unprivileged_userns`, after setup-bazel's sandbox step |
| `docker-server.json` | `docker version --format '{{json .Server}}'` against `LEGION_TEST_DOCKER_HOST`: `Version`, `ApiVersion`, and the `Name` and `Version` of the `containerd` and `runc` components |
| `docker-info.json` | `docker info --format '{{json .}}'` against `LEGION_TEST_DOCKER_HOST`: `Driver`, `CgroupDriver`, and `DriverStatus`, whose `driver-type` row a daemon on containerd's image store reports; these daemons run the overlay2 store and report none |

A file a directory lacks is a command the runner does not have or a setting its kernel does not have: the browser container has no `sudo` (`sudo -n true` exits 127 there), and no test Docker.

Run: [actions run 50394745688](https://github.com/cybermonklabs/legion/actions/runs/50394745688), on the branch `scratch/capture-host-ids` at commit `080bc68efd6f303e4b15adcecc9c3832b79aeccd`, 2026-12-18: `amd64` on `ubuntu-24.04` and `arm64` on `ubuntu-24.04-arm`, each after setup-bazel with `test-docker: true`, and `browser` inside the `test-browser` container (`--user 1001`) after setup-bazel.
