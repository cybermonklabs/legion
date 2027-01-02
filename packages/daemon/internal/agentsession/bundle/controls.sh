#!/usr/bin/env bash
# Apply each control patch to private copies of the affected files and require its named failure.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
daemon=$(cd "$here/../../.." && pwd)
root=$(cd "$daemon/../.." && pwd)
if (($# == 0)); then
    for patch in "$here"/controls/*.patch; do
        set -- "$@" "$(basename "$patch" .patch)"
    done
fi
for control in "$@"; do
    case "$control" in
        hook-event) test='^TestClaudeEnvoyRefused$'; message='bundle refusal omitted "hooks/hooks.json: event UserPromptSubmit"';;
        bearer-file) test='^TestClientDefinitionRefused$/^bearerTokenFile$'; message='client definition refused for the wrong reason';;
        client-secret) test='^TestClientDefinitionRefused$/^(clientSecretFile|oauth|implicit_oauth|session)$'; message='invalid client definition loaded';;
        auth) test='^TestClientDefinitionRefused$/^(oauth|implicit_oauth|session|none)$'; message='invalid client definition loaded';;
        skill-hooks) test='^TestUnsupportedHookSources$/^skill$'; message="want the skill's hooks refused";;
        bundle-agent) test='^(TestUnsupportedHookSources|TestBundleAgentRefusals)$/^(bundle_agent|bundle_hook_refused=.*)$'; message='want bundle-agent extensions refused';;
        plugin-path|parsed-check) test='^TestUnsupportedHookSources$/^outside_a_bundle$'; message='want both plugin placeholders refused outside a bundle';;
        bundle-id) test='^TestBundleHookPathsAndID$'; message='changed with its installation directory';;
        loaded-provenance) test='^TestResolveKeepsLoadedSourceProvenance$'; message='the disappearance of a loaded revision invalidated its provenance';;
        client-bundles) test='^TestClientDefinitionBundles$'; message='client selected bundles';;
        duplicate-hook-keys) test='^TestDuplicateHookKeysRefused$'; message='bundle loaded with duplicate hook keys';;
        client-alias-null) test='^TestClientDefinitionAliasNullRefused$/^(stdio|session)$'; message='client alias was not refused as a duplicate';;
        parsed-client-backstop) test='^TestClientDefinitionAliasNullRefused$/^parsed_backstop$'; message='parsed client server was not refused';;
        manifest-unknown-ignored) test='^TestManifestRefusesUnknownHookKey$'; message='manifest did not refuse unknown key hook';;
        fold-map-keys) test='^TestServerMapKeysAreCaseSensitive$/^(env|server_names)$'; message='distinct environment keys did not load';;
        zero-resume-delay) test='^TestResumeAfterRequiresPositiveDuration$'; message='was not refused by name';;
        stale-prepared-config) test='^TestPreparedConfigRefusesEditedSources$'; message='prepared edit was silently ignored';;
        empty-key-fallback) test='^TestAbsentFieldDoesNotUseEmptyKey$'; message='absent auth returned';;
        mcp-wrapper-unknown-ignored) test='^TestMCPWrapperRefusesUnknownTopLevelKeys$'; message='bundle loaded while ignoring MCP wrapper keys';;
        *) printf 'unknown bundle control: %s\n' "$control" >&2; exit 2;;
    esac
    patch=$here/controls/$control.patch
    work=$(mktemp -d "${TMPDIR:-/tmp}/bundle-control.XXXXXX")
    replacements=()
    while IFS= read -r line; do
        [[ "$line" == '+++ b/'* ]] || continue
        file=${line#'+++ b/'}
        mkdir -p "$work/tree/$(dirname "$file")"
        cp "$root/$file" "$work/tree/$file"
        replacements+=("\"$root/$file\":\"$work/tree/$file\"")
    done < "$patch"
    ((${#replacements[@]} > 0))
    patch --batch --forward --fuzz=0 -p1 -d "$work/tree" < "$patch" > "$work/patch.log" 2>&1
    (IFS=,; printf '{"Replace":{%s}}\n' "${replacements[*]}") > "$work/overlay.json"
    if GOFLAGS=-p=2 go -C "$daemon" test -count=1 -overlay "$work/overlay.json" ./internal/agentsession/bundle -run "$test" > "$work/test.log" 2>&1; then
        printf 'control %s passed against the mutant (%s/test.log)\n' "$control" "$work" >&2
        exit 1
    fi
    if ! grep -Fq -- "$message" "$work/test.log"; then
        printf 'control %s failed without %s (%s/test.log)\n' "$control" "$message" "$work" >&2
        exit 1
    fi
    printf 'control %s failed as expected (%s/test.log)\n' "$control" "$work"
done
