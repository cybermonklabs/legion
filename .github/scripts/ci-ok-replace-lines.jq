# The one parse of the stdout of `ci-ok-replace.sh verdict` (the script belongs to the work that
# runs a cancelled job again), so that no reader of the merge-group verdict reads those lines a
# different way. `replace_records`, over the whole stdout as one string, gives one JSON array of
# records `{job, state, detail, run}`, one a line, in the order of the lines:
#   <job>\tupload\t<dir>                     {job, state: "upload", detail: <dir>, run: null}
#   <job>\treplacing\t<run id>               {job, state: "replacing", detail: null, run: <run id>}
#   <job>\treplacing\tpending                {job, state: "replacing", detail: "pending", run: null}
#   <job>\treplaced\t<conclusion>\t<run id>  {job, state: "replaced", detail: <conclusion>, run: <run id>}
#   <job>\tno-replacement\t<cause>           {job, state: "no-replacement", detail: <cause>, run: null}
# A run id is the decimal number GitHub gives the run, kept as a string, so `run` is null or such a
# number. An empty line gives no record, and a carriage return at the end of a line is not read as
# part of it. Any other line is an error that names it.
#
# Included with `jq -L <this directory>` by `.github/scripts/ci-ok-merge-group.sh#replace_states`
# and `.github/scripts/ci-ok-ended.jq#ci-ok-replace-lines`; tested by
# `.github/scripts/ci-ok-merge-group.test.sh` (the overlay cases).

def replace_records:
  split("\n")
  | map(rtrimstr("\r") | select(. != ""))
  | map(
      split("\t") as $p
      | if ($p | length) == 3 and $p[1] == "upload" then
          {job: $p[0], state: "upload", detail: $p[2], run: null}
        elif ($p | length) == 3 and $p[1] == "replacing" and $p[2] == "pending" then
          {job: $p[0], state: "replacing", detail: "pending", run: null}
        elif ($p | length) == 3 and $p[1] == "replacing" and ($p[2] | test("^[0-9]+$")) then
          {job: $p[0], state: "replacing", detail: null, run: $p[2]}
        elif ($p | length) == 4 and $p[1] == "replaced" and ($p[3] | test("^[0-9]+$")) then
          {job: $p[0], state: "replaced", detail: $p[2], run: $p[3]}
        elif ($p | length) >= 3 and $p[1] == "no-replacement" then
          {job: $p[0], state: "no-replacement", detail: ($p[2:] | join("\t")), run: null}
        else
          error("invalid replacement line: \(.)")
        end
    );
