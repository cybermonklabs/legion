#!/bin/sh
# Run against a locally built Envoy image. Optional inputs exercise the real
# deployment-supplied bundle and rules without storing them in the image.
set -eu
if { [ "$#" -ne 1 ] && [ "$#" -ne 4 ]; } || [ -z "$1" ]; then
    echo 'usage: sh packages/envoy/docker/check-broker-scanner.sh IMAGE [BUNDLE_DIR PRIVATE_RULES_FILE MANIFEST_SHA256]' >&2
    exit 2
fi

docker run --rm --init --pull=never --network=none --entrypoint /bin/sh "$1" -eu -c '
    scanner=/opt/legion/bin/legion
    test -x "$scanner" || { echo "missing scanner: $scanner" >&2; exit 1; }
    test -d /opt/leak-check || { echo "missing checker mount point: /opt/leak-check" >&2; exit 1; }
    test ! -e /opt/leak-check/public-leak-check.sh || { echo "checker bundle was baked into the public image" >&2; exit 1; }
    python3 --version
    printf "%s\n" "broker scanner receipt" | "$scanner" leak-check credentials "broker image receipt"
    # A token-shaped fixture derived from public test text, not a credential.
    python3 -c "import base64, hashlib; print(\"dsp_\" + base64.urlsafe_b64encode(hashlib.sha256(b\"broker scanner receipt fixture\").digest()).decode().rstrip(\"=\"))" \
        | { status=0; "$scanner" leak-check credentials "broker image receipt" >/dev/null 2>&1 || status=$?;
            test "$status" -eq 3 || { echo "credential control returned $status; want 3" >&2; exit 1; }; }
    echo "Broker image scanner: clean input accepted; credential-shaped fixture refused; no checker bundle in image."
'

if [ "$#" -eq 4 ]; then
    docker run --rm --init --pull=never --network=none --entrypoint /bin/sh \
        --mount "type=bind,src=$2,dst=/opt/leak-check,readonly" \
        --mount "type=bind,src=$3,dst=/opt/private-name-rules.toml,readonly" \
        -e PUBLIC_LEAK_CHECK=/opt/leak-check/public-leak-check.sh \
        -e LEGION_PRIVATE_NAME_RULES_FILE=/opt/private-name-rules.toml \
        -e "LEGION_LEAK_CHECKER_MANIFEST_SHA256=$4" "$1" -eu -c '
            scanner=/opt/legion/bin/legion
            status=0
            printf "%s\n" "broker scanner receipt" |
                LEGION_LEAK_CHECKER_MANIFEST_SHA256="$(printf "%064d" 0)" \
                "$scanner" leak-check text "broker image receipt" >/dev/null 2>&1 || status=$?
            test "$status" -eq 2 || { echo "wrong-manifest control returned $status; want 2" >&2; exit 1; }
            status=0
            printf "%s\n" "broker scanner receipt" |
                "$scanner" leak-check text "broker image receipt" >/dev/null 2>&1 || status=$?
            test "$status" -eq 0 || { echo "mounted checker returned $status; want 0" >&2; exit 1; }
            echo "Mounted checker: rejected the wrong manifest and accepted clean input with the configured manifest."
        '
fi
