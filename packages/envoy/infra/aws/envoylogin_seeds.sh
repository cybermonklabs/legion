set -eu
umask 077
chgrp "$LOGIN_SEED_GROUP" "$LOGIN_SEED_DIR"
chmod 0750 "$LOGIN_SEED_DIR"
while [ "$#" -gt 0 ]; do
    file="$LOGIN_SEED_DIR/$1"
    seed=$(aws secretsmanager get-secret-value --secret-id "$2" --query SecretString --output text)
    if [ -z "$seed" ] || [ "$seed" = None ]; then
        printf 'the secret for %s holds no text\n' "$1" >&2
        exit 1
    fi
    printf '%s\n' "$seed" > "$file"
    chgrp "$LOGIN_SEED_GROUP" "$file"
    chmod 0440 "$file"
    shift 2
done
