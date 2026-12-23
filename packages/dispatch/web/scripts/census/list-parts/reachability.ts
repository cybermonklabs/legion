/** Written import edges and bounded view/member reachability, with its ordered witnesses. */
import type ts from "typescript";
import type { CensusHit } from "../census";
import { importsOf } from "../imports";
import { moduleKey, resolved, runtimeRequire } from "./module-identity";
import type { Table } from "./table";

export interface ReachabilityContext {
  table: Table;
  sources: Map<string, ts.SourceFile>;
  owner: Map<string, string>;
  /** The checker of the program `sources` makes, which tells the runtime's `require` from a
   *  binding of the file named so (`runtimeRequire`). */
  checker: ts.TypeChecker;
}
export interface ImportReachability {
  allViewFiles: Set<string>;
  memberParts: Map<string, string[]>;
  report(hits: CensusHit[]): number;
}

function glob(pattern: string): RegExp {
  const regex = pattern
    .split(/(\*\*|\*)/)
    .map((piece) =>
      piece === "**" ? ".*" : piece === "*" ? "[^/]*" : piece.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
    )
    .join("");
  return new RegExp(`^${regex}$`);
}

export function importReachability({
  table,
  sources,
  owner,
  checker,
}: ReachabilityContext): ImportReachability {
  const viewFiles = new Map(
    table.views.map((view) => {
      const patterns = view.files.map(glob);
      return [
        view.view,
        [...sources.keys()].filter((file) => patterns.some((pattern) => pattern.test(file))),
      ];
    })
  );
  const allViewFiles = new Set([...viewFiles.values()].flat());
  const edges = new Map<string, string[]>();
  const memberParts = new Map(table.inventory.map((member) => [member.file, member.parts]));
  const byModule = new Map([...sources.keys()].map((file) => [moduleKey(file), file]));
  for (const [file, source] of sources)
    edges.set(file, [
      ...new Set(
        importsOf(source, false, (callee) => runtimeRequire(checker, callee)).flatMap(
          ({ specifier }) => {
            const key = resolved(file, specifier);
            const target = byModule.get(key) ?? byModule.get(`${key}/index`);
            return target ? [target] : [];
          }
        )
      ),
    ]);
  /** Breadth-first chains do not walk through arbitrary feature helpers. */
  const takes = (starts: string[], delegatedPart?: string): Map<string, string[]> => {
    const found = new Map<string, string[]>();
    const seen = new Set(starts);
    const queue = starts.map((file) => [file]);
    for (let at = 0; at < queue.length; at++) {
      const chain = queue[at];
      const last = chain[chain.length - 1];
      const part = owner.get(moduleKey(last));
      if (part && !found.has(part)) found.set(part, chain);
      for (const next of edges.get(last) ?? [])
        if (
          !seen.has(next) &&
          (next.startsWith("components/") ||
            allViewFiles.has(next) ||
            (delegatedPart !== undefined && memberParts.get(next)?.includes(delegatedPart)))
        ) {
          seen.add(next);
          queue.push([...chain, next]);
        }
    }
    return found;
  };
  return {
    allViewFiles,
    memberParts,
    report(hits) {
      let imports = 0;
      for (const view of table.views) {
        const files = viewFiles.get(view.view) ?? [];
        if (files.length === 0 && view.view === "issues-list") {
          console.log("view issues-list: not at this head");
          continue;
        }
        const found = new Set<string>();
        for (const file of files)
          for (const [part, chain] of takes([file])) {
            found.add(part);
            console.log(`view ${view.view} takes ${part}: ${chain.join(" -> ")}`);
            imports++;
          }
        for (const part of view.expected)
          if (!found.has(part))
            hits.push({
              path: view.files.join(", "),
              detail: `view-misses-part ${part}: view ${view.view}`,
            });
      }
      for (const member of table.inventory) {
        const found = takes([member.file]);
        for (const part of member.parts) {
          if (found.has(part)) continue;
          const chain = takes([member.file], part).get(part);
          if (chain) found.set(part, chain);
        }
        const chains = [...found.values()].map((chain) => chain.join(" -> ")).join("; ");
        console.log(
          `member ${member.file} takes ${[...found.keys()].join(", ") || "none"}${chains ? `: ${chains}` : ""}`
        );
        if (!sources.has(member.file))
          hits.push({
            path: member.file,
            detail: `stale-member ${member.parts.join(", ")}: inventory file is absent`,
          });
        for (const part of member.parts)
          if (!found.has(part))
            hits.push({
              path: member.file,
              detail: `member-misses-part ${part}: inventory requires ${member.parts.join(", ")}`,
            });
      }
      // Canonical helpers outside the fixed views and inventory still have their consumers listed.
      for (const [file, targets] of edges)
        for (const target of targets) {
          const part = owner.get(moduleKey(target));
          if (part && owner.get(moduleKey(file)) !== part)
            console.log(`consumer ${file} takes ${part}: ${file} -> ${target}`);
        }
      return imports;
    },
  };
}
