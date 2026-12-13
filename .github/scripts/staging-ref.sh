#!/usr/bin/env bash
# The route and its priority readers must agree on every staging ref.
UUID_V7_RE='[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}'
# shellcheck disable=SC2034 # The callers read this pattern after sourcing the file.
STAGING_REF_RE="^refs/heads/automation/merge-bot/${UUID_V7_RE}/[1-9][0-9]*$"
