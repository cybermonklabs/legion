set -eu
scratch=$(mktemp -d)
trap 'rm -f "$scratch/previous" "$scratch/current"; rmdir "$scratch"' EXIT
previous="$scratch/previous"
current="$scratch/current"
: > "$previous"
prior=0
ready_metric='{"Name":"BrokerReady","Unit":"Count"}'
policy_metrics='{"Name":"PolicyFresh","Unit":"Count"},{"Name":"UnservableSecrets","Unit":"Count"},{"Name":"RefusedRequests","Unit":"Count"},{"Name":"FailedRequests","Unit":"Count"},{"Name":"PendingRequests","Unit":"Count"}'

while :; do
    ready=0
    if curl -fsS --max-time 5 --output /dev/null "$BROKER_READINESS_URL" 2>/dev/null; then
        ready=1
    fi
    metrics="$ready_metric"
    values="\"BrokerReady\":$ready"
    if curl -fsS --max-time 5 --output "$current" "$BROKER_METRICS_URL" 2>/dev/null &&
        policy=$(awk -v prior="$prior" -v age_limit="$BROKER_POLICY_AGE_LIMIT_SECONDS" \
            -v excluded_codes="$BROKER_REFUSAL_EXCLUDED_CODES" -v pending_code="$BROKER_PENDING_REFUSAL_CODE" '
            function has_code(series, pattern) {
                return series ~ ("[,{]code=\"(" pattern ")\"[,}]")
            }
            /^broker_policy_age_seconds[[:space:]]/ && FILENAME == ARGV[2] {
                policy = 1
                fresh = ($NF ~ /^[0-9]+([.][0-9]+)?([eE][-+]?[0-9]+)?$/ && $NF + 0 < age_limit)
            }
            /^broker_unservable_secrets\{/ && FILENAME == ARGV[2] && $NF + 0 >= 1 { broken++ }
            /^broker_answers_total\{/ && /[,{]outcome="(refused|failed)"[,}]/ && !/[,{]port="edge"[,}]/ {
                series = $0
                sub(/[[:space:]]+[^[:space:]]+[[:space:]]*$/, "", series)
                count = $NF + 0
                if (FILENAME == ARGV[1]) {
                    last[series] = count
                } else if (prior) {
                    outcome = "failed"
                    if (series ~ /[,{]outcome="refused"[,}]/) {
                        if (has_code(series, pending_code)) {
                            outcome = "pending"
                        } else if (has_code(series, excluded_codes)) {
                            next
                        } else {
                            outcome = "refused"
                        }
                    }
                    delta[outcome] += (count >= last[series] ? count - last[series] : count)
                }
            }
            END {
                if (!policy) exit 1
                printf ",\"PolicyFresh\":%d,\"UnservableSecrets\":%d,\"RefusedRequests\":%.0f,\"FailedRequests\":%.0f,\"PendingRequests\":%.0f",
                    fresh, broken, delta["refused"], delta["failed"], delta["pending"]
            }
        ' "$previous" "$current"); then
        metrics="$metrics,$policy_metrics"
        values="$values$policy"
        mv -f "$current" "$previous"
        prior=1
    fi
    printf '{"_aws":{"Timestamp":%s000,"CloudWatchMetrics":[{"Namespace":%s,"Dimensions":[["Environment"]],"Metrics":[%s]}]},"Environment":%s,%s}\n' \
        "$(date -u +%s)" "$BROKER_METRIC_NAMESPACE_JSON" "$metrics" "$BROKER_METRIC_ENVIRONMENT_JSON" "$values"
    sleep 60
done
