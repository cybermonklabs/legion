# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
live_iam_queue
live_iam gke
live_iam dm
live_iam gsa
[ "${CHECK_MISSING[broker]:-}" = skip ] || live_iam broker "$BROKER_NOTE"
live_iam_flush
