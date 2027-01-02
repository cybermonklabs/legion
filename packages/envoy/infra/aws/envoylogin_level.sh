set -eu
trap 'exit 0' TERM
while :; do
    level=$(curl -fsS --max-time 5 "$LOGIN_METRICS_URL" | awk '
        /^broker_nats_callout_login_level[{ ]/ { if (!seen || $NF + 0 < lowest) lowest = $NF + 0; seen = 1 }
        END { if (seen) printf "%d", lowest }')
    if [ -n "$level" ]; then
        printf '{"_aws":{"Timestamp":%s000,"CloudWatchMetrics":[{"Namespace":"EnvoyLogin","Dimensions":[["Service"]],"Metrics":[{"Name":"LoginLevel"}]}]},"Service":"%s","LoginLevel":%s}\n' \
            "$(date -u +%s)" "$LOGIN_SERVICE" "$level"
    fi
    sleep 60 &
    wait "$!"
done
