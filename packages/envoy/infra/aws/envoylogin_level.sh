set -eu
trap 'exit 0' TERM
before=0
while :; do
    read -r level overdue <<EOF
$(curl -fsS --max-time 5 "$LOGIN_METRICS_URL" | awk '
        /^broker_nats_callout_login_level[{ ]/ { if (!seen || $NF + 0 < lowest) lowest = $NF + 0; seen = 1 }
        /^broker_nats_cut_overdue_total[{ ]/ { overdue += $NF }
        END { if (seen) printf "%d %d", lowest, overdue }')
EOF
    if [ -n "$level" ]; then
        printf '{"_aws":{"Timestamp":%s000,"CloudWatchMetrics":[{"Namespace":"EnvoyLogin","Dimensions":[["Service"]],"Metrics":[{"Name":"LoginLevel"},{"Name":"CutsOverdue"}]}]},"Service":"%s","LoginLevel":%s,"CutsOverdue":%s}\n' \
            "$(date -u +%s)" "$LOGIN_SERVICE" "$level" "$((overdue - before))"
        before=$overdue
    fi
    sleep 60 &
    wait "$!"
done
