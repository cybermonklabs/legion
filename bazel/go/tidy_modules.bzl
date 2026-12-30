"""TIDY_MODULES_OUTSIDE_WORK: the modules outside go.work that //bazel/go:check_go_work_sum holds to GOWORK=off go mod tidy.

Each replaces a module with a directory of this repository, so a change there can change what tidy writes for it.
//bazel/go:check_go_modules_listed fails when this list and the tree's go.mod files disagree.
check_go_work_sum's inputs and the graph proxy's sources (module_proxy.bzl) read it: Bazel must know those files before any action runs, so the go.mod contents cannot choose them.
"""

TIDY_MODULES_OUTSIDE_WORK = ["packages/envoy/alerts/check"]
