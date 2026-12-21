"""Selectors for the file kinds that checks read across Bazel packages."""

KINDS = {
    "dockerfile": struct(
        names = ["Dockerfile"],
        name_prefixes = ["Dockerfile."],
        name_suffixes = [".Dockerfile"],
    ),
    "action": struct(names = ["action.yml", "action.yaml"]),
    "package_json": struct(names = ["package.json"]),
    "mise": struct(names = [".mise.toml", "mise.toml", ".mise.local.toml", "mise.local.toml", ".tool-versions"]),
    "go_source": struct(name_suffixes = [".go"]),
    "build_file": struct(names = ["BUILD", "BUILD.bazel"]),
    "github": struct(directories = [".github"]),
    "workflows": struct(directories = [".github/workflows"]),
    "mise_config": struct(directories = [".config/mise", ".mise"]),

    # Envoy's text guards, temporary-directory check, caller census and module walks,
    # the Dispatch operating-limits check, the daemon API census and the workspace checksum check.
    "dispatch_guard_source": struct(name_suffixes = [".js", ".py", ".sh", ".sql", ".ts"]),
    "go_module": struct(names = ["go.mod", "go.work"]),
    "go_test_source": struct(name_suffixes = ["_test.go"]),
    "operating_limits": struct(names = ["operating_limits.go"]),
    "typescript_source": struct(name_suffixes = [".ts", ".tsx"]),

    # The requests package's one-writer scan of Envoy's .go and .sh files.
    "shell_script": struct(name_suffixes = [".sh"]),
}
