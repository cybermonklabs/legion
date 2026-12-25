#!/bin/sh
if [ -z "${DEMO_API_KEY:-}" ]; then
  echo "DEMO_API_KEY is not set" >&2
  exit 1
fi
last4="$(printf '%s' "$DEMO_API_KEY" | tail -c 4)"
echo "DEMO_API_KEY reached this command: ${#DEMO_API_KEY} characters, ending in ${last4}"
