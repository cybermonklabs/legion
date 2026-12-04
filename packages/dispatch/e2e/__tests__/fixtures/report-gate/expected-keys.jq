# One [source key, project] pair per passing test, independent of the gate.
def passing($path):
  (.specs[]? | ($path + [.title] | tojson) as $key
    | .tests[]? | select(any(.results[]?; .status == "passed"))
    | [$key, .projectName]),
  (.suites[]? | passing($path + [.title]));
[.suites[]? | passing([.title])] | unique[] | tojson
