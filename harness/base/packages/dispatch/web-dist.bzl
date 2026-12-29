"""Package the production bundle without its route-budget metadata."""

def _image_web_dist_impl(ctx):
    dist = ctx.file.dist
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        inputs = [dist],
        outputs = [output],
        arguments = [dist.path, output.path],
        command = """set -eu
shopt -s dotglob nullglob
metadata=("$1"/.vite/*)
[[ ${#metadata[@]} == 1 && -f "$1/.vite/manifest.json" ]]
mkdir -p "$2"
for path in "$1"/*; do
    if [[ ${path##*/} != .vite ]]; then
        # The sandbox can present files of the input tree as symlinks.
        cp -RL -- "$path" "$2/"
    fi
done
""",
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchImageWebDist",
        progress_message = "Packaging the Dispatch web files for %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

image_web_dist = rule(
    implementation = _image_web_dist_impl,
    attrs = {"dist": attr.label(mandatory = True, allow_single_file = True)},
)
