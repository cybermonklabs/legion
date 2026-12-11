# The event step's outputs, as `name=value` lines, from the fields bazel/bazel-select.sh
# event-fields prints: pull_request (true, or empty) and labels (the labels as JSON, [] on a run
# that does not select as a pull request), the outputs ci.yaml's label terms and its pull-request
# gates read. One program, run by jq for both of its readers: the event-fields verb, which writes
# these lines to $GITHUB_OUTPUT, and the effective verb, which gives them for the local event.
if .selects_as_pull_request then "pull_request=true", "labels=\(.pull_request.labels | tojson)"
else "pull_request=", "labels=[]" end
