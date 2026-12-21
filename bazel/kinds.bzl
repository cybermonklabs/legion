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

    # check_biome_tree walks from the checkout root.
    # The shipped Biome CLI enables JS/TS, JSON, CSS, GraphQL, HTML and Grit, not Markdown or
    # YAML (biome_service's `stable` feature and biome_languages' file sources in Biome 2.5.15).
    "biome": struct(
        names = [".editorconfig", ".gitignore", ".ignore", "mcmod.info"],
        name_suffixes = [
            ".astro",
            ".cjs",
            ".code-snippets",
            ".code-workspace",
            ".css",
            ".cts",
            ".gql",
            ".graphql",
            ".graphqls",
            ".grit",
            ".html",
            ".js",
            ".json",
            ".jsonc",
            ".jsonld",
            ".jsx",
            ".mjs",
            ".mts",
            ".sublime-build",
            ".sublime-commands",
            ".sublime-completions",
            ".sublime-keymap",
            ".sublime-macro",
            ".sublime-menu",
            ".sublime-mousemap",
            ".sublime-project",
            ".sublime-settings",
            ".sublime-theme",
            ".sublime-workspace",
            ".sublime_metrics",
            ".sublime_session",
            ".svelte",
            ".svg",
            ".ts",
            ".tsx",
            ".vue",
            ".webapp",
            ".webmanifest",
        ],
    ),
    # check_daemon_api_contract reads the content of changelog fragments under a .changes
    # directory at any depth; release_push_fold_orphans checks their paths, including new fragment
    # directories that no package list names yet.
    "changelog_fragment": struct(dir_names = [".changes"]),
}
