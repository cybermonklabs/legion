set -uo pipefail
mkdir -p /work/tmp/bc
cat > /work/tmp/bc/srv-same1-swap-20-21.patch <<'CONTROL_EOF'
--- a/packages/envoy/internal/dispatch/refs/referenced_by.go
+++ b/packages/envoy/internal/dispatch/refs/referenced_by.go
@@ -97,20 +97,32 @@
 	if err != nil {
 		return ReferencedByPage{}, err
 	}
-	at := 0
+	type flatRow struct {
+		edge  Edge
+		key   string
+		nodes int
+	}
+	var flat []flatRow
 	for _, source := range sources {
 		for _, edge := range source.edges {
-			switch {
-			case at >= end:
-				page.More = true
-			case at >= offset:
-				page.Edges = append(page.Edges, edge)
-				if len(page.Sources) == 0 || page.Sources[len(page.Sources)-1].Key != source.key {
-					page.Sources = append(page.Sources, ReferencedBySource{Key: source.key, Nodes: source.nodes})
-				}
-			}
-			at++
-		}
+			flat = append(flat, flatRow{edge, source.key, source.nodes})
+		}
+	}
+	if len(flat) > 20 {
+		flat[19], flat[20] = flat[20], flat[19]
+	}
+	at := 0
+	for _, row := range flat {
+		switch {
+		case at >= end:
+			page.More = true
+		case at >= offset:
+			page.Edges = append(page.Edges, row.edge)
+			if len(page.Sources) == 0 || page.Sources[len(page.Sources)-1].Key != row.key {
+				page.Sources = append(page.Sources, ReferencedBySource{Key: row.key, Nodes: row.nodes})
+			}
+		}
+		at++
 	}
 	if err := withholdUnreadNames(ctx, q, who, query.Viewer, &page); err != nil {
 		return ReferencedByPage{}, err
CONTROL_EOF
cat > /work/tmp/bc/srv-same2-swap-in-card.patch <<'CONTROL_EOF'
--- a/packages/envoy/internal/dispatch/refs/referenced_by.go
+++ b/packages/envoy/internal/dispatch/refs/referenced_by.go
@@ -97,20 +97,37 @@
 	if err != nil {
 		return ReferencedByPage{}, err
 	}
-	at := 0
+	type flatRow struct {
+		edge  Edge
+		key   string
+		nodes int
+	}
+	var flat []flatRow
 	for _, source := range sources {
 		for _, edge := range source.edges {
-			switch {
-			case at >= end:
-				page.More = true
-			case at >= offset:
-				page.Edges = append(page.Edges, edge)
-				if len(page.Sources) == 0 || page.Sources[len(page.Sources)-1].Key != source.key {
-					page.Sources = append(page.Sources, ReferencedBySource{Key: source.key, Nodes: source.nodes})
-				}
-			}
-			at++
-		}
+			flat = append(flat, flatRow{edge, source.key, source.nodes})
+		}
+	}
+	if len(flat) > 20 {
+		for i := 0; i < 19; i++ {
+			if flat[i].key == flat[19].key {
+				flat[i], flat[19] = flat[19], flat[i]
+				break
+			}
+		}
+	}
+	at := 0
+	for _, row := range flat {
+		switch {
+		case at >= end:
+			page.More = true
+		case at >= offset:
+			page.Edges = append(page.Edges, row.edge)
+			if len(page.Sources) == 0 || page.Sources[len(page.Sources)-1].Key != row.key {
+				page.Sources = append(page.Sources, ReferencedBySource{Key: row.key, Nodes: row.nodes})
+			}
+		}
+		at++
 	}
 	if err := withholdUnreadNames(ctx, q, who, query.Viewer, &page); err != nil {
 		return ReferencedByPage{}, err
CONTROL_EOF
cat > /work/tmp/bc/web-fp1-whole-read.patch <<'CONTROL_EOF'
--- a/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
+++ b/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
@@ -319,7 +319,7 @@
 }
 
 export function ReferencedBy(props: ReferencedByProps): ReactNode {
-  if (parseNodeReference(props.reference)?.kind !== "issue") return <WholeList {...props} />;
+  if (parseNodeReference(props.reference)?.kind !== "issue" || props.reference !== "") return <WholeList {...props} />;
   return props.page ? <CountedPages {...props} /> : <PagedList {...props} count={undefined} />;
 }
CONTROL_EOF
cat > /work/tmp/bc/web-fp2d-prefetch-after-answer.patch <<'CONTROL_EOF'
diff --git a/packages/dispatch/web/src/features/refs/referenced-by-pages.ts b/packages/dispatch/web/src/features/refs/referenced-by-pages.ts
index aab38a37ce..47cab1ddf7 100644
--- a/packages/dispatch/web/src/features/refs/referenced-by-pages.ts
+++ b/packages/dispatch/web/src/features/refs/referenced-by-pages.ts
@@ -100,12 +100,24 @@ export const referencedByPagesQuery = (reference: string, surface: ReferencedByS
         limit: REFERENCED_BY_PAGE_ROWS,
         offset: pageParam,
       };
-      if (surface !== "details" || pageParam !== 0) return api.getReferencedByPage(request);
+      if (surface !== "details" || pageParam !== 0) {
+        const read = api.getReferencedByPage(request);
+        if (pageParam === 0)
+          void read
+            .then((first) =>
+              first.more ? api.getReferencedByPage({ ...request, offset: REFERENCED_BY_PAGE_ROWS }) : undefined
+            )
+            .catch(() => undefined);
+        return read;
+      }
       sends += 1;
       const sent = sends;
       const page = api.getReferencedByPage(request);
       void readCountAfter(client, reference, surface, sent);
-      return { ...(await page), sent };
+      const first = await page;
+      if (first.more)
+        void api.getReferencedByPage({ ...request, offset: REFERENCED_BY_PAGE_ROWS }).catch(() => undefined);
+      return { ...first, sent };
     },
     queryKey: ["referenced-by", reference, surface] as const,
   });
CONTROL_EOF
cat > /work/tmp/bc/web-fp3b-region-delay.patch <<'CONTROL_EOF'
--- a/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
+++ b/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
@@ -1,6 +1,6 @@
 import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
 import type { Ref, RefObject } from "react";
-import { type ReactNode, useId, useRef, useState } from "react";
+import { type ReactNode, useEffect, useId, useRef, useState } from "react";
 import { flushSync } from "react-dom";
 import { Link } from "react-router-dom";
 
@@ -491,6 +491,11 @@
   read: ListRead;
   under: (rowCount: number, rowAt: RowAt) => ReactNode;
 }): ReactNode {
+  const [shown, setShown] = useState(false);
+  useEffect(() => {
+    const timer = setTimeout(() => setShown(true), 250);
+    return () => clearTimeout(timer);
+  }, []);
   const groups = groupBySource(edges ?? [], nodesOf);
   const tokens = LIST_TOKENS[page ? "page" : "app"];
   let rowCount = 0;
@@ -519,6 +524,7 @@
   };
   const failed = standsFailed(read) || (retried === undefined && failedLast);
 
+  if (!shown) return null;
   return (
     <section aria-label="Referenced by" className={`space-y-2 ${className ?? ""}`} id={toggle?.id}>
       {toggle === undefined ? (
CONTROL_EOF
cat > /work/tmp/bc/web-fp4c-delay-fetch.patch <<'CONTROL_EOF'
diff --git a/packages/dispatch/web/src/features/refs/referenced-by-pages.ts b/packages/dispatch/web/src/features/refs/referenced-by-pages.ts
index aab38a37ce..d9e2f4121c 100644
--- a/packages/dispatch/web/src/features/refs/referenced-by-pages.ts
+++ b/packages/dispatch/web/src/features/refs/referenced-by-pages.ts
@@ -100,6 +100,7 @@ export const referencedByPagesQuery = (reference: string, surface: ReferencedByS
         limit: REFERENCED_BY_PAGE_ROWS,
         offset: pageParam,
       };
+      await new Promise((resolve) => setTimeout(resolve, 250));
       if (surface !== "details" || pageParam !== 0) return api.getReferencedByPage(request);
       sends += 1;
       const sent = sends;
CONTROL_EOF
cat > /work/tmp/bc/web-fp5-rows-delay.patch <<'CONTROL_EOF'
diff --git a/packages/dispatch/web/src/features/refs/ReferencedBy.tsx b/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
index 793a963979..5a4ae1f308 100644
--- a/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
+++ b/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
@@ -1,6 +1,6 @@
 import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
 import type { Ref, RefObject } from "react";
-import { type ReactNode, useId, useRef, useState } from "react";
+import { type ReactNode, useEffect, useId, useRef, useState } from "react";
 import { flushSync } from "react-dom";
 import { Link } from "react-router-dom";
 
@@ -485,7 +485,12 @@ function PagedList({
   const queryClient = useQueryClient();
   const pagesRead = referencedByPagesQuery(reference, page ? "details" : "header");
   const query = useInfiniteQuery({ ...pagesRead, ...freshness });
-  const edges = heldReferencedByRows(query.data);
+  const [lateData, setLateData] = useState(query.data);
+  useEffect(() => {
+    const timer = setTimeout(() => setLateData(query.data), 250);
+    return () => clearTimeout(timer);
+  }, [query.data]);
+  const edges = heldReferencedByRows(lateData);
   const sources = heldReferencedBySources(query.data);
   const held = edges?.length ?? 0;
   const more = query.hasNextPage;
CONTROL_EOF
cat > /work/tmp/bc/web-same3-drawn-count.patch <<'CONTROL_EOF'
diff --git a/packages/dispatch/web/src/features/refs/ReferencedBy.tsx b/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
index ea9b817ed2..c7a5dc149e 100644
--- a/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
+++ b/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
@@ -590,8 +590,8 @@ function PagedList({
           );
         }
         if (paged !== undefined) {
-          return paged.more(known ?? held, {
-            counted: known !== undefined,
+          return paged.more(held, {
+            counted: true,
             entry: rowAt,
             next:
               more && held < paged.drawn + REFERENCED_BY_PAGE_ROWS
CONTROL_EOF
cat > /work/tmp/bc/web-same6-row-moves.patch <<'CONTROL_EOF'
diff --git a/packages/dispatch/web/src/features/refs/ReferencedBy.tsx b/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
index ea9b817ed2..7156c4eae8 100644
--- a/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
+++ b/packages/dispatch/web/src/features/refs/ReferencedBy.tsx
@@ -709,6 +709,7 @@ function ListDrawing({
 
   return (
     <section aria-label="Referenced by" className={`space-y-2 ${className ?? ""}`} id={toggle?.id}>
+      {page && count !== undefined ? <p>{count} rows</p> : null}
       {toggle === undefined ? (
         <h3 className={`text-sm font-semibold ${tokens.heading}`}>
           Referenced by{count === undefined ? "" : ` (${count})`}
CONTROL_EOF
cat > /work/tmp/bc/web-same7-refresh.patch <<'CONTROL_EOF'
--- a/packages/dispatch/web/src/api/event-refresh.ts
+++ b/packages/dispatch/web/src/api/event-refresh.ts
@@ -422,16 +422,6 @@
         );
       },
     },
-    {
-      queryKey: ["referenced-by"],
-      when: (data) => heldPagesVerdict(data, node, edge) === "chosen",
-    },
-    {
-      queryKey: ["referenced-by-count"],
-      when: (data, query, client) =>
-        countOfNoHeldPage(data, query, client) ||
-        heldPagesVerdict(pagesOfCount(query, client), node, edge) === "past",
-    },
   ];
 }
 
@@ -441,14 +431,10 @@
       queryKey: ["references", "to", reference],
       when: (_data, query) => query.queryKey.length === 3 || query.queryKey[3] === "node",
     },
-    { queryKey: ["referenced-by", reference] },
-    { queryKey: ["referenced-by-count", reference], when: countOfNoHeldPage },
   ];
 }
 
 const EVERY_REFERENCED_BY_LIST: readonly RefreshTarget[] = [
-  { queryKey: ["referenced-by"] },
-  { queryKey: ["referenced-by-count"], when: countOfNoHeldPage },
 ];
 
 function eventDocument(event: DispatchEvent): string | undefined {
CONTROL_EOF
ROOT=$PWD; OUT=/work/evidence; mkdir -p "$OUT"
failures=0
echo "TESTED HEAD $(git rev-parse HEAD)"
echo "MERGE BASE TREE $(git -C "$RT_SECOND_ROOT" rev-parse HEAD)"
git diff --quiet HEAD || { echo "DIRTY TREE"; exit 3; }
initdb_path=$(command -v initdb || find /usr/lib/postgresql -path '*/bin/initdb' -print -quit)
export DISPATCH_E2E_PG_BIN=${initdb_path%/*}
(cd "$RT_SECOND_ROOT" && bun install --frozen-lockfile && cd packages/dispatch && bun run build:contracts && bun run build:web) > "$OUT/base-build.log" 2>&1; echo "BASE-BUILD-EXIT $?"
export DISPATCH_E2E_MAIN_WEB_DIST="$RT_SECOND_ROOT/packages/dispatch/web/dist"
bun install --frozen-lockfile > "$OUT/head-install.log" 2>&1; echo "HEAD-INSTALL-EXIT $?"
cd "$ROOT/packages/dispatch"
control() {
  local name=$1 patch=$2 file=$3 re=$4
  echo "=== CONTROL $name"
  git -C "$ROOT" apply --recount "$patch" || { echo "CONTROL $name: PATCH DID NOT APPLY"; failures=$((failures+1)); return; }
  git -C "$ROOT" diff --stat | cat
  cfg=""; case "$file" in *.main-bundle.ts) cfg="--config=e2e/main-bundle.config.ts";; esac
  bun run e2e -- $cfg "$file" --project=chromium -g "$re" --reporter=list --retries=0 > "$OUT/ctl-$name.txt" 2>&1; ctl_rc=$?; echo "CONTROL $name EXIT $ctl_rc"
  if [ "$ctl_rc" -ne 1 ] || ! grep -qE "^\s+[0-9]+ failed" "$OUT/ctl-$name.txt" || grep -qE "Cannot find module|Could not resolve|SyntaxError:|build failed|undefined:" "$OUT/ctl-$name.txt"; then echo "CONTROL $name DID NOT FAIL AS REQUIRED"; failures=$((failures+1)); fi
  grep -E '^\s+[0-9]+ (passed|failed|skipped|flaky|did not run)' "$OUT/ctl-$name.txt"
  grep -nE '^\s+Error: ' -A1 "$OUT/ctl-$name.txt" | head -6 | cut -c1-300
  git -C "$ROOT" checkout -q -- .
  git -C "$ROOT" diff --quiet HEAD && echo "CONTROL $name REVERTED"
}
FP=e2e/referenced-by-pages.e2e.ts; AM=e2e/referenced-by-as-main.main-bundle.ts
H="today's header opens Referenced by on its first page"; N="the new page's References opens Referenced by on its first page"
for m in fp1:web-fp1-whole-read fp2:web-fp2d-prefetch-after-answer fp3:web-fp3b-region-delay fp4:web-fp4c-delay-fetch fp5:web-fp5-rows-delay; do
  control "${m%%:*}-header" "/work/tmp/bc/${m#*:}.patch" "$FP" "$H"
  control "${m%%:*}-new" "/work/tmp/bc/${m#*:}.patch" "$FP" "$N"
done
control same1-swap-20-21 /work/tmp/bc/srv-same1-swap-20-21.patch "$AM" "(today's header draws main's rows|draws main's rows page by page)"
control same2-swap-in-card /work/tmp/bc/srv-same2-swap-in-card.patch "$AM" "(today's header draws main's rows|draws main's rows page by page)"
control same3-drawn-count /work/tmp/bc/web-same3-drawn-count.patch "$AM" "draws main's rows page by page"
control same6-row-moves /work/tmp/bc/web-same6-row-moves.patch "$AM" "takes a press while its count is out"
control same7-refresh /work/tmp/bc/web-same7-refresh.patch "$AM" "open list shows a link added and removed"
echo "FAILURES $failures"
[ "$failures" -eq 0 ]
