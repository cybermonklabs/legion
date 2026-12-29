# shellcheck shell=bash

# load_function <file> <name>: defines the one function <name> of a script, without running the
# script. Apart from test-lib.sh, because bun_test_start_settings_checkout reads test-lib.sh and
# refuses an eval there.
load_function() {
  local file=$1 name=$2 body
  body=$(sed -n "/^$name() {\$/,/^}\$/p" "$file")
  if [ -z "$body" ]; then
    echo "FAIL: could not extract $name from $file" >&2
    exit 1
  fi
  eval "$body"
}
