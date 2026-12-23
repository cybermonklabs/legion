# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
# operator-token-minters/step-gke-iam.sh: the steps "live: GKE IAM", "live: Deployment Manager" and
# "live: minters". Sourced by operator-token-minters.sh, whose header says what each step checks. The
# broker check's PASS names the members it allows, the one by UID with the cluster it was read on, or
# why that one is not known (BROKER_NOTE, broker-uid.sh). The checks are queued and run together
# (live_iam_queue, live_iam_flush), so their Policy Analyzer calls are made first, in this order, and
# one jq reads their answers.
live_iam_queue
live_iam gke
live_iam dm
live_iam gsa
[ "${CHECK_MISSING[broker]:-}" = skip ] || live_iam broker "$BROKER_NOTE"
live_iam_flush
