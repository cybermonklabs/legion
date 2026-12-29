# The arguments that release-plan.sh takes for the family $family, one a line, from
# release-version-args.json. For a family that is absent or malformed it gives nothing, so jq -e fails.
(.[$family] | select(type == "object")) as $e
| $e.npm as $npm
| $e.patch_paths as $patch
| ($e.paths | select(type == "array" and length > 0)) as $paths
| select(($npm | type == "array") and ($patch | type == "array"))
| select(all($patch[]; . as $path | $path != "--" and ($paths | index($path)) != null))
| [($npm[] | "--npm", .), ($patch[] | "--patch-path", .), "--", $paths[]]
| select(all(type == "string" and length > 0 and ((contains("\n") or contains("\u0000")) | not))) | .[]
