def matches($pattern): type == "string" and test($pattern);

($ARGS.named.mode == "publication") as $publication
| (if $publication then {} else {"envoy-infra-v": true} end) as $reserved_prefixes
|
[if type != "object" then error("release inventory must be an object") else to_entries[] end
 | .key as $family
 | if (.value | type) != "object" then error("release family \($family | @json) must be an object")
   elif $family == "envoy_infra" and (.value | has("changelog"))
     then error("changelog family \($family) is reserved for release planning")
   elif $publication and (.value | has("publication")) and $family != "envoy_infra"
     then error("release family \($family) cannot be publication only")
   elif (.value | has("changelog") | not) and ($publication and $family == "envoy_infra" | not) then empty
   elif ($family | matches("\\A[A-Za-z_][A-Za-z0-9_-]*\\z") | not) then error("invalid changelog family key \($family | @json)")
   elif ($family | IN("families", "legion_targets", "infra_targets", "contract_order", "legion_embed_ready", "worker_any_reserved"))
     then error("changelog family \($family) is reserved for release planning")
   else
     (if $family == "envoy_infra" then .value.publication else .value.changelog end) as $release
     | .value.notes_artifact as $artifact
     | if ($release | type) != "object" then error("release family \($family) has invalid changelog metadata")
       elif ($release.prefix | matches("\\A[A-Za-z0-9._][A-Za-z0-9._-]*\\z") | not)
         then error("release family \($family) has an invalid changelog prefix")
       elif ($release.package | matches("\\A[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*\\z") | not)
         then error("release family \($family) has an invalid changelog package")
       elif $publication and ($artifact | matches("\\A[A-Za-z0-9][A-Za-z0-9._-]*\\z") | not)
         then error("release family \($family) has an invalid notes artifact")
       else [$family, $release.prefix, $release.package] + (if $publication then [$artifact] else [] end)
       end
   end] as $rows
| reduce $rows[] as [$family, $prefix, $package, $artifact] ({prefixes: $reserved_prefixes, artifacts: {}};
    if (.prefixes | has($prefix)) then error("release family \($family) has duplicate changelog prefix \($prefix)")
    elif $publication and (.artifacts | has($artifact)) then error("release family \($family) has duplicate notes artifact \($artifact)")
    else .prefixes[$prefix] = true | if $publication then .artifacts[$artifact] = true else . end end)
| $rows[] | @tsv
