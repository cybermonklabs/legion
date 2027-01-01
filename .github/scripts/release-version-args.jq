# The arguments that release-plan.sh takes for the family $family, one a line, from
# release-version-args.json. For a family that is absent or malformed it gives nothing, so jq -e fails.
#
# When a family has "content_decision": true, only --npm (and optionally --pre-build)
# arguments are emitted: the release decision uses packed-content comparison
# (release-pack-decision.sh) instead of path-based triggers (release-bump.sh).
# The paths and patch_paths fields are retained for the coverage test
# (release_paths_test.py) but are not passed to release-plan.sh.
(.[$family] | select(type == "object")) as $e
| $e.npm as $npm
| if $e.content_decision == true then
    select($npm | type == "array")
    | [($npm[] | "--npm", .),
       if ($e.pre_build | type) == "string" and ($e.pre_build | length) > 0
       then ("--pre-build", $e.pre_build) else empty end]
    | select(all(type == "string" and length > 0 and (contains("\n") | not))) | .[]
  else
    $e.patch_paths as $patch
    | ($e.paths | select(type == "array" and length > 0)) as $paths
    | select(($npm | type == "array") and ($patch | type == "array"))
    | [($npm[] | "--npm", .), ($patch[] | "--patch-path", .), "--", $paths[]]
    | select(all(type == "string" and length > 0 and (contains("\n") | not))) | .[]
  end
