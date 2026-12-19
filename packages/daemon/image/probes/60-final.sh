#!/bin/sh
# The image's final checks, as the runtime user. First the release check: release-revision-check.sh
# fails on a legion that names no commit, or, in a release (LEGION_RELEASE_BUILD=true, which the
# probe runner passes through), on CI's fixed revision. Then: the profile's agent/agent.db, which
# Oh My Pi's first run (layer 15) makes, is in the image and not empty, since Oh My Pi holds a create
# race on that file (18 failures in 300 starts in a fresh home, 0 in 300 when it exists); each plugin
# root's package.json names this checkout's manifest version, or the release's; /opt/legion, its
# bin/ and githooks/ and the role mount points under /var/run/legion are root's, mode 0755, the
# mount points empty, and testpg.log root's, mode 0444 and empty; pg_textsearch's files are root's,
# mode 0644; everything under the plugin roots and gh-extensions is root's and writable by no one
# else; nothing under /usr/lib/openssh or /usr/bin/ssh-agent carries a set-id bit; /etc/gitconfig
# holds the four pack settings at their values; git, jj and gh resolve to Legion's wrappers in
# /opt/legion/bin, each real binary behind one runs, and a commit through the git wrapper carries
# its Omp-Session and Legion-Role trailers; the real gh runs `gh stack` from a data directory laid
# out as the shim lays a role's, at the version gh-stack's row pins; flock, nc, tar, patch (GNU's),
# npm and bazel are each at the path the installs and wrappers call them by; bazelisk's files are
# root's, and `bazel --version` with every proxy at a closed port answers .bazelversion's Bazel
# from bazelisk's home; pi-envoy's dispatch shim prints its help under the image's bun; legion
# names the stamped commit and, in a release, the plugin pair, and `legion version --contracts` the
# stamped merge order, which a legion linked with no stamp numbers by id instead; and
# `legion probe-image` passes the launch probes and every image-site capability, the agents'
# models left unresolved (--skip-agent-models), since a pod brings the operator's configuration.
# The stamped values the image's legion links are stamp.env's, written by the build from the same
# status, as main's build passed them as ARGs.
set -eu
. /probe/files/stamp.env
BAZEL_VERSION="$(cat /probe/files/bazelversion)"
GH_STACK_TOOL="$(cut -d ' ' -f 2 /probe/files/gh-stack-row)"
sh /probe/files/release-revision-check.sh "${LEGION_RELEASE_BUILD:-}"
    set -eu; \
    test -s /home/legion/.omp/profiles/legion/agent/agent.db; \
    for plugin in pi-envoy pi-legion; do \
      case "$plugin" in pi-envoy) want="${PI_ENVOY_VERSION:-}" ;; *) want="${PI_LEGION_VERSION:-}" ;; esac; \
      if [ -n "$want" ]; then source="the release's"; else \
        source="this commit's"; want="$(jq -er '.version | strings' "/probe/files/source/$plugin.json")"; \
      fi; \
      have="$(jq -er '.version | strings' "/opt/legion/$plugin/package.json")"; \
      echo "$plugin: /opt/legion/$plugin $have, $source $want"; test "$have" = "$want"; \
    done; \
    for dir in /opt/legion /opt/legion/bin /opt/legion/githooks /var/run/legion /var/run/legion/gh /var/run/legion/private \
      /var/run/legion/state /var/run/legion/agent-secrets; do \
      owner="$(stat -c '%u:%g %a' "$dir")"; echo "$dir: $owner"; test "$owner" = "0:0 755"; \
    done; \
    for dir in /var/run/legion/gh /var/run/legion/private /var/run/legion/state /var/run/legion/agent-secrets; do \
      test -z "$(ls -A "$dir")"; \
    done; \
    testpg_log="$(stat -c '%u:%g %a %s' /var/run/legion/testpg.log)"; echo "/var/run/legion/testpg.log: $testpg_log"; \
    test "$testpg_log" = "0:0 444 0"; \
    for file in /usr/lib/postgresql/18/lib/pg_textsearch.so \
      /usr/share/postgresql/18/extension/pg_textsearch.control /usr/share/postgresql/18/extension/pg_textsearch--*.sql; do \
      owner="$(stat -c '%u:%g %a' "$file")"; echo "$file: $owner"; test "$owner" = "0:0 644"; \
    done; \
    plugins="$(find /opt/legion/pi-envoy /opt/legion/pi-legion /opt/legion/claude-envoy /opt/legion/gh-extensions \( ! -user 0 -o ! -group 0 -o -perm /022 \) -print)"; \
    echo "plugin and gh extension files not root's alone: ${plugins:-none}"; test -z "$plugins"; \
    stat -c '%a %n' /usr/lib/openssh/ssh-keysign /usr/bin/ssh-agent; \
    setid="$(find /usr/lib/openssh /usr/bin/ssh-agent -perm /6000)"; echo "set-id bits: ${setid:-none}"; test -z "$setid"; \
    git="$(command -v git)"; echo "git: $git"; test "$git" = /opt/legion/bin/git; /usr/bin/git --version; \
    for setting in core.packedGitWindowSize=32m core.packedGitLimit=256m pack.windowMemory=64m core.deltaBaseCacheLimit=64m; do \
      key="${setting%%=*}"; value="$(/usr/bin/git config --system --get "$key" || true)"; \
      echo "gitconfig: $key=$value"; test "$key=$value" = "$setting"; \
    done; \
    jj="$(command -v jj)"; echo "jj: $jj"; test "$jj" = /opt/legion/bin/jj; /usr/local/bin/jj --version; \
    hook="$(stat -c '%u:%g %a' /opt/legion/githooks/pre-push)"; echo "pre-push hook: $hook"; \
    test "$hook" = "0:0 755"; test -x /opt/legion/githooks/pre-push; \
    prepush="$(stat -c '%u:%g %a' /opt/legion/githooks/prepush-check)"; echo "prepush-check: $prepush"; \
    test "$prepush" = "0:0 755"; test -x /opt/legion/githooks/prepush-check; \
    prepush_work="$(stat -c '%u:%g %a' /opt/legion/githooks/prepush-work)"; echo "prepush-work: $prepush_work"; \
    test "$prepush_work" = "0:0 755"; test -x /opt/legion/githooks/prepush-work; \
    flock="$(command -v flock)"; echo "flock: $flock"; test "$flock" = /usr/bin/flock; \
    nc="$(command -v nc)"; echo "nc: $nc"; test "$nc" = /usr/bin/nc; \
    tar="$(command -v tar)"; echo "tar: $tar"; test "$tar" = /usr/bin/tar; \
    patch="$(command -v patch)"; patch_version="$(patch --version | sed -n 1p)"; echo "patch: $patch $patch_version"; \
    test "$patch" = /usr/bin/patch; case "$patch_version" in "GNU patch "*) ;; *) exit 1 ;; esac; \
    legion="$(command -v legion)"; echo "legion: $legion"; test "$legion" = /opt/legion/bin/legion; \
    probe="$(mktemp -d)"; git init -q "$probe"; \
    GIT_AUTHOR_NAME='Image probe' GIT_AUTHOR_EMAIL=image-probe@example.invalid \
      GIT_COMMITTER_NAME='Image probe' GIT_COMMITTER_EMAIL=image-probe@example.invalid \
      LEGION_ROLE=tester DISPATCH_HOST=omp DISPATCH_SESSION_ID=image-probe \
      git -C "$probe" commit --allow-empty -q -m probe; \
    message="$(git -C "$probe" log -1 --format=%B)"; printf 'probe commit:\n%s\n' "$message"; \
    printf '%s\n' "$message" | grep -qx 'Omp-Session: image-probe'; \
    printf '%s\n' "$message" | grep -qx 'Legion-Role: tester'; \
    rm -rf "$probe"; \
    gh="$(command -v gh)"; echo "gh: $gh"; test "$gh" = /opt/legion/bin/gh; /usr/local/bin/gh --version; \
    ghdata="$(mktemp -d)"; mkdir -p "$ghdata/gh/extensions"; ln -s /opt/legion/gh-extensions/gh-stack "$ghdata/gh/extensions/gh-stack"; \
    stack="$(XDG_DATA_HOME="$ghdata" XDG_CONFIG_HOME="$ghdata/config" XDG_STATE_HOME="$ghdata/state" XDG_CACHE_HOME="$ghdata/cache" \
      GH_CONFIG_DIR="$ghdata/gh-config" GH_NO_UPDATE_NOTIFIER=1 GH_STACK_NO_UPDATE_NOTIFIER=1 GH_TELEMETRY=0 /usr/local/bin/gh stack --version)"; \
    rm -rf "$ghdata"; echo "gh stack: $stack"; test "$stack" = "gh stack version ${GH_STACK_TOOL##*@}"; \
    npm="$(command -v npm)"; echo "npm: $npm"; test "$npm" = /usr/local/bin/npm; \
    bazel="$(command -v bazel)"; echo "bazel: $bazel"; test "$bazel" = /usr/local/bin/bazel; \
    test "$(readlink /usr/local/bin/bazel)" = bazelisk; \
    bazel_files="$(find /usr/local/bin/bazelisk /opt/bazelisk /home/legion/.bazeliskrc \( ! -user 0 -o ! -group 0 -o -perm /022 \) -print)"; \
    echo "bazelisk and Bazel files not root's alone: ${bazel_files:-none}"; test -z "$bazel_files"; \
    bazel_version="$(cd /tmp && USE_BAZEL_VERSION="$BAZEL_VERSION" HTTPS_PROXY=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9 bazel --version)"; \
    echo "bazel --version: $bazel_version"; test "$bazel_version" = "bazel ${BAZEL_VERSION}"; \
    DISPATCH_HOST=omp DISPATCH_SESSION_ID=image-check HOME=/tmp \
      /opt/legion/pi-envoy/bin/dispatch --help > /tmp/dispatch-help; \
    echo "dispatch: $(sed -n 1p /tmp/dispatch-help)"; grep -q '^Usage: dispatch ' /tmp/dispatch-help; \
    rm /tmp/dispatch-help; \
    agent_secrets="$(command -v agent-secrets)"; test "$agent_secrets" = /opt/legion/bin/agent-secrets; \
    version="$(legion version)"; echo "$version"; \
    expected="legion (devel) commit ${LEGION_REVISION}"; \
    if [ -n "${PI_LEGION_VERSION:-}" ] && [ -n "${PI_ENVOY_VERSION:-}" ]; then \
      expected="$(printf '%s\nplugins @sjawhar/pi-legion %s @sjawhar/pi-envoy %s' "$expected" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION")"; \
    fi; \
    test "$version" = "$expected"; \
    contracts="$(legion version --contracts)"; echo "$contracts"; \
    last="$(jq -e max /probe/files/source/released-contracts.json)"; \
    expected="$(printf '%s\n' "${LEGION_CONTRACT_ORDER:-}" | awk -F, -v l="$last" 'sub(/^v1:/, "") { print "contract", l + NF; print "order stamped"; for (k = 1; k <= NF; k++) print $k, l + k }')"; \
    test "$(printf '%s\n' "$contracts" | awk 'NR > 2 && NF == 3 { print $1, $2; next } 1')" = "$expected"; \
    legion probe-image --plugin-root /opt/legion/pi-legion --envoy-plugin-root /opt/legion/pi-envoy --claude-root /opt/legion/claude-envoy --claude-code-pin /opt/legion/claude-code --skip-agent-models; \
    agent-secrets --help >/dev/null
