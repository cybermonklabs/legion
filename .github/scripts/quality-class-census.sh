#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

unclassified=$(git ls-files ':(attr:!quality-class)' ':(attr:-quality-class)' ':(attr:quality-class)')
[ -z "$unclassified" ] || { echo "::error file=.gitattributes::these tracked paths have no quality-class value; give each a line in .gitattributes (tools/quality/internal/census/classes.go lists the classes):"; printf '%s\n' "$unclassified"; exit 1; }
nested=$(git ls-files ':(glob)**/.gitattributes' | grep -vx '.gitattributes' || true)
[ -z "$nested" ] || { echo "::error file=.gitattributes::the census lives in the root .gitattributes alone; move these files' lines there:"; printf '%s\n' "$nested"; exit 1; }
echo "every tracked path has a quality class in the root .gitattributes"
