include "custom";
    [split("\n")[] | select(length > 0) | split("/") | {ns: .[0], sa: .[1]}] as $pairs
    | custom_resources($names) as $custom
    | [([$pairs[].ns] | unique)[] as $n
       | ([$pairs[] | select(.ns == $n) | "\(.ns)/\(.sa)"] | join(", ")) as $guarding
       | $custom[] | ("create", "update", "patch") as $verb
       | {verb: $verb, group, resource, sub: "", ns: $n, name: "",
          label: ("\($verb) \(.resource).\(.group) in \($n)" + (if $style == "guard" then ", guarding \($guarding)" else "" end))}
       | . + {key: ([.verb, .group, .resource, .sub, .ns, .name] | join("|"))}]
