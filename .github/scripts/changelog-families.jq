def matches($pattern): type == "string" and test($pattern);

[if type != "object" then error("release inventory must be an object") else to_entries[] end
 | .key as $family
 | if (.value | type) != "object" then error("release family \($family | @json) must be an object")
   elif (.value | has("changelog") | not) then empty
   elif ($family | matches("\\A[A-Za-z_][A-Za-z0-9_-]*\\z") | not) then error("invalid changelog family key \($family | @json)")
   elif ($family | IN("envoy_infra", "legion_targets", "legion_embed_ready", "worker_any_reserved"))
     then error("changelog family \($family) is reserved for release planning")
   elif (.value.changelog | type) != "object" then error("release family \($family) has invalid changelog metadata")
   elif (.value.changelog.prefix | matches("\\A[A-Za-z0-9._][A-Za-z0-9._-]*\\z") | not)
     then error("release family \($family) has an invalid changelog prefix")
   elif (.value.changelog.package | matches("\\A[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*\\z") | not)
     then error("release family \($family) has an invalid changelog package")
   else [$family, .value.changelog.prefix, .value.changelog.package]
   end] as $rows
| reduce $rows[] as [$family, $prefix] ({"envoy-infra-v": true};
    if has($prefix) then error("release family \($family) has duplicate changelog prefix \($prefix)")
    else .[$prefix] = true end)
| $rows[] | @tsv
