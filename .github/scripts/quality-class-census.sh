#!/usr/bin/env bash
# The census of file classes, the check "Check every tracked path has a quality class", as a script
# its Bazel target runs (//.github/scripts:quality_class_census, in a test leg of ci.yaml): every
# path git tracks has a quality-class value in the root .gitattributes
# (tools/quality/internal/census/classes.go lists the classes), and no other .gitattributes file
# is tracked, since the census lives in the root one alone.
#
# Exits 1 naming each path that fails either rule.
#
# Run from anywhere in the checkout: .github/scripts/quality-class-census.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail

cd "$(dirname "$0")/../.."

unclassified=$(git ls-files ':(attr:!quality-class)' ':(attr:-quality-class)' ':(attr:quality-class)')
[ -z "$unclassified" ] || { { printf '%s' 'these tracked paths have no quality-class value; give each a line in .gitattributes (tools/quality/internal/census/classes.go lists the classes):' | ci_log_command error file=.gitattributes || exit "$?"; }; printf '%s\n' "$unclassified"; exit 1; }
nested=$(git ls-files ':(glob)**/.gitattributes' | grep -vx '.gitattributes' || true)
[ -z "$nested" ] || { { printf '%s' "the census lives in the root .gitattributes alone; move these files' lines there:" | ci_log_command error file=.gitattributes || exit "$?"; }; printf '%s\n' "$nested"; exit 1; }
echo "every tracked path has a quality class in the root .gitattributes"
