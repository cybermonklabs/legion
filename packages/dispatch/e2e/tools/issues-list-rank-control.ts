/** Plant one c-effective v31 source fault in a DIFFERENT scratch checkout. Build that checkout's
 *  dashboard, then run its unchanged browser row: every control must fail, never invert a test.
 *  This command builds nothing, runs nothing, and refuses its own checkout. */
import { readFileSync, realpathSync, writeFileSync } from "node:fs";
import { isAbsolute, join } from "node:path";
import { fileURLToPath } from "node:url";

const [target, control] = process.argv.slice(2);
const controls = ["a", "b", "c", "d", "e", "f", "g", "h", "i-hidden", "i-shown", "j"];
if (!target || !isAbsolute(target) || !control || !controls.includes(control)) {
  throw new Error(`supply an absolute scratch checkout and one of ${controls.join(", ")}`);
}
const root = realpathSync(target);
if (root === realpathSync(fileURLToPath(new URL("../../../../", import.meta.url)))) {
  throw new Error("refusing to plant a fault in this command's own checkout");
}
const feature = "packages/dispatch/web/src/features/issues-list/";
const planned = new Map<string, string>();
function replace(path: string, from: string, to: string) {
  const text = planned.get(path) ?? readFileSync(join(root, path), "utf8");
  if (text.split(from).length !== 2)
    throw new Error(`${path}: the control's exact source seam is missing or repeated`);
  planned.set(path, text.replace(from, to));
}
const rank = `${feature}list-rank.ts`;
const mark = `${feature}RankMark.tsx`;
const table = "packages/dispatch/web/src/features/project/IssuesTable.tsx";

switch (control) {
  case "a":
    // A deliberately incomplete browser model: only loaded rows and their blocked_by links.
    // It cannot observe the hidden project, done boundary or completed stack lending.
    replace(
      rank,
      `const reads = useQueries({
    queries: rankedPages.map(({ page, issues }) => ({
      ...issueListRankQuery(issues),
      enabled: page.rankPlacement !== true,
    })),
  });`,
      `const held = pages.flatMap((page) => page?.items ?? []) as unknown as {
    key: string; rank: string; status: string; blocked_by?: readonly string[];
  }[];
  const reads = useQueries({
    queries: rankedPages.map(({ page, issues }) => ({
      ...issueListRankQuery(issues),
      enabled: page.rankPlacement !== true,
      queryFn: async (): Promise<DeliveryRankAnswer> => {
        const source = (key: string, visited: readonly string[] = []): { key: string; chain: RankLink[] } => {
          const own = held.find((row) => row.key === key)!;
          let best = { key, chain: [] as RankLink[] };
          if (visited.includes(key)) return best;
          for (const lender of held.filter((row) => row.status !== "done" && row.blocked_by?.includes(key))) {
            const parent = source(lender.key, [...visited, key]);
            const bestRow = held.find((row) => row.key === best.key)!;
            const parentRow = held.find((row) => row.key === parent.key)!;
            if (parentRow.rank < bestRow.rank) best = { key: parent.key, chain: [...parent.chain, { issue: lender.key, blocked_by: own.key }] };
          }
          return best;
        };
        return { read_at: new Date().toISOString(), stack_lending: [], order: issues.map((issue) => {
          const from = source(issue);
          return { issue, inherits: from.key !== issue, ...(from.key === issue ? {} : { rank_source: from.key }), rank_chain: from.chain, rank_inputs: from.chain.map((link) => link.issue), done_boundary: [] };
        }) };
      },
    })),
  });`
    );
    break;
  case "b":
    // RankMark draws only the own/inherited word: no source link, chain or dated stack lending.
    // Its real body stays in the file under another name, unused, so the file keeps RankMarks
    // and every other name the table and its columns import.
    replace(
      mark,
      "export function RankMark({ issueKey }: { issueKey: string }): ReactNode {",
      `export function RankMark({ issueKey }: { issueKey: string }): ReactNode {
  const mark = useContext(RankMarksContext)?.marks.get(issueKey);
  if (mark?.entry === undefined) return null;
  return <div>{mark.entry.inherits ? "Inherited rank" : "Own rank"}</div>;
}

function unplantedRankMark({ issueKey }: { issueKey: string }): ReactNode {`
    );
    break;
  case "c":
    replace(
      `${feature}list-pages.ts`,
      'import { compareListIssues, type ListIssue, listPosition } from "./list-order";',
      'import { compareListIssues, type ListIssue, listPosition } from "./list-order";\nimport { useIssueListRanks } from "./list-rank";'
    );
    // The held rows' cache also keys on the effective order, so a rank answer that arrives
    // after its page still reorders the rows.
    replace(
      `${feature}list-pages.ts`,
      `const previous = useRef<{ pages: typeof pages; joined: ListIssue[] } | undefined>(undefined);
  const cached = previous.current;
  const joined =
    cached !== undefined &&
    cached.pages.length === pages.length &&
    pages.every((page, index) => page === cached.pages[index])
      ? cached.joined
      : pages.flatMap((page) => page?.items ?? []);
  if (cached?.joined !== joined) previous.current = { pages, joined };`,
      `const ranks = useIssueListRanks(pages);
  const positions = new Map<string, number>();
  for (const [pageIndex, page] of pages.entries()) {
    const first = page?.items?.[0]?.key;
    const answer = first === undefined ? undefined : ranks.get(first)?.read.data;
    if (answer !== undefined && "order" in answer) {
      for (const [at, entry] of answer.order.entries()) positions.set(entry.issue, pageIndex * ISSUE_LIST_PAGE_SIZE + at);
    }
  }
  const order = [...positions].join();
  const previous = useRef<{ pages: typeof pages; order: string; joined: ListIssue[] } | undefined>(undefined);
  const cached = previous.current;
  const joined =
    cached !== undefined &&
    cached.order === order &&
    cached.pages.length === pages.length &&
    pages.every((page, index) => page === cached.pages[index])
      ? cached.joined
      : pages.flatMap((page) => page?.items ?? []).sort((a, b) => (positions.get(a.key) ?? 0) - (positions.get(b.key) ?? 0));
  if (cached?.joined !== joined) previous.current = { pages, order, joined };`
    );
    break;
  case "d":
    replace(
      table,
      "<RankMarks marks={ranks} opened={openedRanks}>",
      '<RankMarks marks={listing.across.sort === "rank" ? ranks : new Map()} opened={openedRanks}>'
    );
    break;
  case "e":
    replace(
      mark,
      "{lending.length === 0 ? null : (",
      "{entry?.inherits !== true || lending.length === 0 ? null : ("
    );
    break;
  case "f":
    replace(
      rank,
      "if (!access && (!write || event.issue_key === null)) return [];",
      'return [{ queryKey: ["issues-list-rank"] }];'
    );
    break;
  case "g":
    replace(
      rank,
      "const scope = new Set(query.queryKey.slice(1));",
      `const scope = new Set(query.queryKey.slice(1));
        for (const active of client?.getQueryCache().findAll({ queryKey: ["issues-list-rank"], type: "active" }) ?? []) {
          for (const key of active.queryKey.slice(1)) scope.add(key);
        }`
    );
    break;
  case "h":
    replace(
      rank,
      'const access = event.type === "project.access_changed";',
      'if (changes?.has("blocked_by")) return [];\n  const access = event.type === "project.access_changed";'
    );
    break;
  case "i-hidden":
    replace(
      rank,
      "if (client === undefined || !rank.isActive()) return false;",
      'if (document.visibilityState === "hidden") return false;\n  if (client === undefined || !rank.isActive()) return false;'
    );
    replace(
      "packages/dispatch/web/src/api/query-refresh.ts",
      "if (!focusManager.isFocused()) {",
      'if (!focusManager.isFocused() && query.queryKey[0] !== "issues-list-rank") {'
    );
    break;
  case "i-shown":
    replace(
      rank,
      "const timestamp = z.string().refine(isTimestamp);",
      "let hiddenRank = false;\nconst timestamp = z.string().refine(isTimestamp);"
    );
    replace(
      rank,
      "enabled: page.rankPlacement !== true,",
      "enabled: page.rankPlacement !== true && !hiddenRank,"
    );
    replace(
      rank,
      'const access = event.type === "project.access_changed";',
      'if (document.visibilityState === "hidden") hiddenRank = true;\n  const access = event.type === "project.access_changed";'
    );
    break;
  case "j":
    replace(
      rank,
      `            for (const boundary of entry.done_boundary) {
              scope.add(boundary);
              done.add(boundary);
            }`,
      ""
    );
    break;
}
for (const [path, content] of planned) writeFileSync(join(root, path), content);
console.log(`Planted c-effective ${control} in ${root}: ${[...planned.keys()].join(", ")}`);
