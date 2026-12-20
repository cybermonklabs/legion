#!/usr/bin/env bash
# infra-job.sh [--dry-run] [--keep-job]: round 4's infra Job at the final head, through the runner:
# lib.sh and infra-command.sh as one command, on round 3's class and memory.
set -u
. "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/common.sh"
options "$@"
F=$(commit_param final_head) || exit 64
text=$(command_text "$jobs_here/infra-command.sh" FINAL_HEAD="$F") || exit 64
launch r4-infra infra-job "$F" "INFRA-8446 r4 infra Job at ${F:0:12}" "$text" \
	--mem 14Gi --deadline 7200
