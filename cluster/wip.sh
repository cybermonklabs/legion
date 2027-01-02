#!/usr/bin/env bash
# wip.sh <message>: commit everything in dsrc and push it to the repair's scratch branch
set -euo pipefail
cd /legion/scratch/tmp/pcw/dsrc
git add -A packages docs scripts .dispatch tools 2>/dev/null || git add -A packages
git diff --cached --quiet || git commit -q -m "$1" -m "Legion-Role: implementer
Omp-Session: 01a2d4a7-34a8-77b9-b419-b535a6faf97e"
git push -q origin HEAD:refs/heads/INFRA-10582/project-callers-repair
git rev-parse HEAD
