# `fields` is a Cloud Logging entry's line as its fields, and `line_fields` a line of a server's
# stderr as its fields. A line takes one of three forms: slog's text line, which opens with
# `time=`, `level=` and `msg=` and whose `key=value` fields `text_fields` reads, a quoted value
# unquoted; slog's JSON object (`time`, `level`, `msg`, then each attribute); and the JSON object of
# packages/envoy/internal/logging's NewCloudHandler (`time`, `severity`, `message`, then each
# attribute). The server's default logger writes slog's text, its writers with handlers of their
# own write slog's JSON, and a build that logs through NewCloudHandler writes the Cloud form;
# Logging stores a JSON line as the entry's jsonPayload, a Cloud line with its severity moved onto
# the entry, and a text line as its textPayload. Each reader gives a line of slog's forms its `msg`
# as `message` and its `level` as `severity`, named as Cloud Logging names it (slog's WARN is
# WARNING), and `fields` gives a Cloud payload its entry's severity, so a read selects a line by its
# message and its severity in any form. `text_fields` reads a field as Go's dispatchlog.TextLine
# does: a key holds no space, quote or equals sign, and a value is a quoted Go string that ends at a
# space or the line's end, or a word that does not open with a quote. TextLine refuses whole a line
# with any other field or one that does not open as slog's does, so `text_fields` gives such a line
# no fields rather than read the fields around it: another program's line that holds a `key=value`
# and one with a quoted value that runs on past its closing quote among them. `line_fields` takes a
# JSON object with a string `severity` and `message` as the Cloud form, and one with a string
# `level` and `msg` as slog's; any other JSON value gives no fields. Production holds every form
# through a rollout and after a rollback, and a driver boots base builds beside this tree's
# (lib-baseline.sh), so a read of a log an earlier build can write takes `fields` or `line_fields`.
# `json_line_fields` is the reader of this tree's own server: the server writes slog's text and its
# writers with handlers of their own slog's JSON, so it takes every form as `line_fields` does. A
# JSON line still being written does not parse, so neither gives it fields. `record` is a list of
# values as one line of a shell's read, split by the unit separator (0x1f), each value empty where
# it is null and with no control character, each made a space, so no separator or newline stands
# inside one: a read split at tabs would lose an empty value, since bash's read takes a tab for a
# space.
def slog_line: (.level | type) == "string" and (.msg | type) == "string";
def from_slog: .message = .msg | .severity = (.level | if . == "WARN" then "WARNING" else . end);
def text_fields:
  "(?:\"(?:[^\"\\\\]|\\\\.)*\"|[^\" ][^ ]*)?" as $value
  | select(test("^time=\($value) level=\($value) msg=\($value)(?: [^ \"=]+=\($value))* ?$"))
  | [scan("(?:^| )([^ \"=]+)=(\($value))")
     | {key: .[0], value: (.[1] | if startswith("\"") then (fromjson? // .) else . end)}]
  | from_entries | from_slog;
def fields:
  if (.jsonPayload | type) == "object" then
    .severity as $severity | .jsonPayload | if slog_line then from_slog else .severity = $severity end
  elif (.textPayload | type) == "string" then .textPayload | rtrimstr("\n") | text_fields
  else {} end;
def line_fields:
  if startswith("{") then
    fromjson? | objects
    | if (.severity | type) == "string" and (.message | type) == "string" then .
      elif slog_line then from_slog
      else empty end
  else text_fields end;
def json_line_fields: line_fields;
def record: map(if . == null then "" else tostring | gsub("[[:cntrl:]]"; " ") end) | join("\u001f");
