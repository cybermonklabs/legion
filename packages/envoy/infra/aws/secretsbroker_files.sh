set -eu
umask 077
chgrp "$BROKER_FILES_GID" "$BROKER_FILES_DIR"
chmod 0750 "$BROKER_FILES_DIR"

write_file() {
    destination="$BROKER_FILES_DIR/$2"
    temporary=$(mktemp "$BROKER_FILES_DIR/.secret.XXXXXX")
    trap 'rm -f "$temporary"' EXIT
    aws secretsmanager get-secret-value --secret-id "$1" --query SecretString --output text > "$temporary"
    if [ ! -s "$temporary" ] || grep -qx None "$temporary"; then
        printf 'Secrets Manager returned no text for %s\n' "$2" >&2
        exit 1
    fi
    chgrp "$BROKER_FILES_GID" "$temporary"
    chmod 0440 "$temporary"
    mv -f "$temporary" "$destination"
    trap - EXIT
}
