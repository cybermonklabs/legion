# The jq definitions every shell and jq read of Dispatch's lines takes: lib.sh's `entry_fields`,
# which the acceptance drivers put before their programs, and the same file read by the scripts
# outside this package (scripts/e2e/lib/rig.sh's read_entry_fields, dev-stack.sh, excerpt-writes.sh,
# dispatch-doc-links.sh). A read of a file, unlike a source of lib.sh, runs none of its driver steps.
#
# `fields` is a Cloud Logging entry's line as its fields, and `line_fields` a line of a server's
# stderr as its fields, each in either form a build of the server writes it. This tree's server
# writes each line as one JSON object (packages/envoy/internal/logging's NewCloudHandler), which
# Logging stores as the entry's jsonPayload; an earlier build writes slog's text line, the entry's
# textPayload, whose `key=value` fields `text_fields` reads, a quoted value unquoted, with `msg` as
# `message`. Production holds both forms through a rollout and after a rollback, and a driver boots
# base builds beside this tree's (lib-baseline.sh), so a read of a log an earlier build can write
# takes `fields` or `line_fields`. A read of a log only this tree's own server writes takes
# `json_line_fields`, `line_fields` of the JSON form alone, which gives a text line no fields, so a
# line of the wrong form is not read as the line it waits for. A JSON line still being written does
# not parse, so neither gives it fields. `record` is a list of values as one line of a shell's read,
# split by the unit separator (0x1f), each value empty where it is null and with no control
# character, each made a space, so no separator or newline stands inside one: a read split at tabs
# would lose an empty value, since bash's read takes a tab for a space.
def text_fields:
  [scan("(?:^| )([A-Za-z0-9_.-]+)=(\"(?:[^\"\\\\]|\\\\.)*\"|[^ ]*)")
   | {key: .[0], value: (.[1] | if startswith("\"") then (fromjson? // .) else . end)}]
  | from_entries | .message = .msg;
def fields:
  if (.jsonPayload | type) == "object" then .jsonPayload
  elif (.textPayload | type) == "string" then .textPayload | text_fields
  else {} end;
def line_fields: if startswith("{") then fromjson? | objects else text_fields end;
def json_line_fields: if startswith("{") then fromjson? | objects else empty end;
def record: map(if . == null then "" else tostring | gsub("[[:cntrl:]]"; " ") end) | join("\u001f");
