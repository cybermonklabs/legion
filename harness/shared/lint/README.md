# Lint targets and baselines

Each tool's `lint/<tool>/targets.bzl` defines its Bazel tests and their inputs. Run a target with `bazel test //lint/<tool>:<name>`. The tests run the pinned tool and compare its findings with the checked-in baseline for that target.

For a class target, declare any configuration or source files it follows in `data`. If the root package does not export a settings file directly, select it by `paths` with `tree_files` over `//:tree`.

A finding outside the baseline fails as `new`. An entry that no longer matches fails as `stale`. A tool that cannot finish also fails; an unreadable report is not a clean report. Some targets also forbid findings at a given severity, even when they match the baseline.

For tools other than dependency-cruiser, a list is a JSON object keyed by repository-relative path and then rule. Each unit of the count covers one finding. Line numbers and messages do not determine a match, so editing or moving the flagged line within the same file does not invalidate the entry. Dependency-cruiser uses its own known-violations JSON array.

```json
{
  "scripts/example.sh": {
    "SC2086": {
      "count": 1
    }
  }
}
```

Run `bazel run //lint/<tool>:<name>.update` to rewrite the list after fixing findings. Review the diff: an ordinary change can remove entries, not add them. If you move a whole file, move its entries to the new path. If you move only the flagged code to a different file, fix or suppress the finding there.

A tool's adoption is the change that adds its first list. That change touches only the tool's settings, pin and own `lint/<tool>/` package. A later rule, limit or version upgrade may list its findings on `main` once, in a change limited to that tool's settings, pin and lists. A new target may also list its findings on `main` in a change limited to those files and the target definition. If the new target lands with its program or module source, it can list findings only in files that existed at the merge base.

Give each in-code suppression a reason on the same line. The reason tells the reviewer why the rule does not apply to that code. A generated file uses its language's comment marker for `Code generated … DO NOT EDIT.` before the first non-comment line. The test skips findings in that file; a reviewer reads each added header as a suppression.
