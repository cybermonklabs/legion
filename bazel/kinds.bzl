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
    "native_source": struct(name_suffixes = [".c", ".h", ".s", ".S", ".cc", ".cpp", ".cxx", ".hh", ".hpp", ".proto"]),
}
