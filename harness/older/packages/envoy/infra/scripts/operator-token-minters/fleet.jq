include "rec";
      ([.[].unreachable[]?] | unique) as $unreachable
      | (if ($unreachable | length) > 0 then ["unreachable", ($unreachable | join(", "))] | rec else empty end),
        (.[].resources[]? as $m
         | (($m.name // "") | capture("/locations/(?<l>[^/]+)/memberships/(?<id>[^/]+)$") // {l: "", id: ($m.name // "")}) as $n
         | (($m.endpoint.gkeCluster.resourceLink // "")
            | capture("^//container\\.googleapis\\.com/projects/(?<p>[^/]+)/(locations|zones)/(?<l>[^/]+)/clusters/(?<c>[^/]+)$")
            // {p: "", l: "", c: ""}) as $g
         | ["member", $n.id, $n.l, $g.p, $g.l, $g.c] | rec)
