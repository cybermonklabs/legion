import { describe, expect, spyOn, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, renderHook, waitFor } from "@testing-library/react";
import { http } from "msw";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import * as ts from "typescript";

import { ApiError, api } from "../api/client";
import { unknownEventTargets } from "../api/event-refresh";
import { landIssueWrite, mergeIssue } from "../api/issue-cache";
import { issuePageQuery, issueQuery } from "../api/queries";
import { DispatchQueryClient } from "../api/query-client";
import { refreshQueries } from "../api/query-refresh";
import type { ArchitectureTree, IssueDetails } from "../api/types";
import { ThreadBody } from "../features/inbox/ThreadBody";
import { answeredLooks, cachedLook, cacheOf, shownOn } from "../features/issue/issue-field-looks";
import { IssuePageReadContext, useIssueRead } from "../features/issue/issue-page-read";
import { useIssueComponents } from "../features/issue/useIssueComponents";
import { comment, issue as fixture, specArtifact } from "../features/margin/margin-fixture";
import { useRecordRecents } from "../features/search/recents";
import { replyRow } from "../features/threads/replies-fixture";
import { answerRequests } from "./network";
import { answerIssuePatches } from "./send-answers";

const WEB_SRC = join(import.meta.dir, "..");

function isTestPath(rel: string): boolean {
  return (
    /\.test\.tsx?$/.test(rel) ||
    /(^|\/)__tests__\//.test(rel) ||
    /fixture/i.test(rel) ||
    /\.coverage\.ts$/.test(rel) ||
    rel.endsWith(".d.ts")
  );
}

function listFiles(root: string, dir: string, out: string[]): string[] {
  for (const name of readdirSync(dir).sort()) {
    const full = join(dir, name);
    if (statSync(full).isDirectory()) listFiles(root, full, out);
    else if (/\.tsx?$/.test(name) && !isTestPath(relative(root, full))) out.push(full);
  }
  return out;
}

type CallKind =
  | "api.getIssue"
  | "getQueryData"
  | "invalidateQueries"
  | "issuePageQuery"
  | "issueQuery"
  | "setQueryData"
  | "useIssueDetail"
  | "useIssueRead";

type Classification =
  | "cache-helper"
  | "inside-issue-page"
  | "outside-pages"
  | "query-definition"
  | "shell-on-issue-address"
  | "writer-exact"
  | "writer-prefix";

interface CallSite {
  readonly callee: CallKind;
  readonly enclosing: string;
  readonly file: string;
  readonly line: number;
}

interface ClassifiedSite {
  readonly allowedCallees: readonly CallKind[];
  readonly classification: Classification;
  readonly reason: string;
}

/**
 * Every non-test call site in `web/src` that reads or writes an issue's detail query
 * (`issueQuery`, `issuePageQuery`, `useIssueRead`, `useIssueDetail`, `api.getIssue`, and
 * `setQueryData`, `getQueryData`, `invalidateQueries` on a key starting `["issue", …]`).
 *
 * Keyed by `<file>#<enclosing>` (the module path under `web/src` and the nearest named enclosing
 * function or `<top-level>`). Any new call site fails `IssueCacheReaderWriterInventory` until
 * classified here with its expected request form and cache behaviour.
 */
const INVENTORY: Readonly<Record<string, ClassifiedSite>> = {
  // Query definitions and issue-page read helper
  "api/queries.ts#issueQuery": {
    allowedCallees: ["api.getIssue"],
    classification: "query-definition",
    reason:
      "Shared issue query (no referenced_by_count option): the stored count, or the live one where none is stored.",
  },
  "api/queries.ts#issuePageQuery": {
    allowedCallees: ["api.getIssue"],
    classification: "query-definition",
    reason: "Issue-page query carrying stored or stored_or_live and newer-request ordering.",
  },
  "features/issue/issue-page-read.ts#useIssueRead": {
    allowedCallees: ["issuePageQuery", "issueQuery"],
    classification: "query-definition",
    reason: "Reads issuePageQuery when IssuePageReadContext holds the key, else issueQuery.",
  },

  // Readers inside the two issue pages (must read via useIssueRead / useIssueDetail)
  "features/issue/useIssueDetail.ts#useIssueDetail": {
    allowedCallees: ["useIssueRead"],
    classification: "inside-issue-page",
    reason: "Reads the page's issue for today's page and the new page's header slot.",
  },
  "features/issue/IssuePage.tsx#IssueDetail": {
    allowedCallees: ["useIssueDetail", "useIssueRead"],
    classification: "inside-issue-page",
    reason:
      "Today's issue page reads its own issue through useIssueDetail, and its documents' addresses through useIssueRead, under stored_or_live.",
  },
  "features/issue-page/IssueOutlinePage.tsx#IssueOutline": {
    allowedCallees: ["useIssueRead"],
    classification: "inside-issue-page",
    reason: "New issue page reads its own issue through useIssueRead under stored.",
  },
  "features/dashboard/DashboardTab.tsx#DashboardTab": {
    allowedCallees: ["useIssueRead"],
    classification: "inside-issue-page",
    reason: "Dashboard tab mounted inside either issue page shares its page form.",
  },
  "features/dashboard/useWaitingItems.ts#useWaitingItems": {
    allowedCallees: ["useIssueRead"],
    classification: "inside-issue-page",
    reason: "Dashboard waiting items mounted inside either issue page shares its page form.",
  },
  "features/margin/useMarginSheet.ts#useMarginSheet": {
    allowedCallees: ["useIssueRead"],
    classification: "inside-issue-page",
    reason: "Margin mounted beside either issue page shares its page form; elsewhere issueQuery.",
  },
  "features/activity/ActivityLine.tsx#SavedVersionLine": {
    allowedCallees: ["useIssueRead"],
    classification: "inside-issue-page",
    reason: "Activity line inside an issue page shares its page form.",
  },
  "features/inbox/DefinePopover.tsx#citedText": {
    allowedCallees: ["issuePageQuery", "api.getIssue"],
    classification: "inside-issue-page",
    reason:
      "Define's citation of the enclosing page's own spec reads issuePageQuery in its page form; another issue's spec, and any spec outside the pages, keeps the bare api.getIssue.",
  },

  // App shell on an issue page's address
  "features/search/recents.ts#useRecordRecents": {
    allowedCallees: ["issuePageQuery"],
    classification: "shell-on-issue-address",
    reason: "Records the open issue page's title using the form of the page that address opens.",
  },

  // Readers outside the two issue pages (must keep bare issueQuery)
  "features/inbox/ThreadBody.tsx#CommentThreadBody": {
    allowedCallees: ["issueQuery"],
    classification: "outside-pages",
    reason: "Inbox comment thread body reads the issue with no count option.",
  },
  "features/inbox/ThreadBody.tsx#MessageThreadBody": {
    allowedCallees: ["issueQuery"],
    classification: "outside-pages",
    reason: "Inbox message thread body reads the issue with no count option.",
  },
  "features/inbox/PaneDocument.tsx#useDocumentAtBlock": {
    allowedCallees: ["issueQuery"],
    classification: "outside-pages",
    reason: "Inbox document pane reads the issue with no count option.",
  },
  "features/architecture/ComponentDetails.tsx#IssueChildren": {
    allowedCallees: ["issueQuery"],
    classification: "outside-pages",
    reason: "Architecture tree parent row is outside the issue pages.",
  },
  "features/refs/RefPreview.tsx#IssuePreview": {
    allowedCallees: ["issueQuery"],
    classification: "outside-pages",
    reason: "Hover preview of another issue reads it with no count option.",
  },
  "features/refs/reference-target.ts#prefetchReference": {
    allowedCallees: ["issueQuery", "getQueryData"],
    classification: "outside-pages",
    reason: "Hover prefetch of another issue reads it with no count option.",
  },
  "features/search/SendToAgentOffer.tsx#useSendToAgentOffer": {
    allowedCallees: ["issueQuery"],
    classification: "outside-pages",
    reason: "Search bar offer is outside the issue pages.",
  },
  "features/project/issues-table-data.ts#useIssueTableItems": {
    allowedCallees: ["issueQuery"],
    classification: "outside-pages",
    reason: "Project issues table bulk fetch is outside the issue pages.",
  },

  // Cache readers that inspect cached issue details directly
  "api/event-refresh.ts#cachedIssueDocumentIds": {
    allowedCallees: ["getQueryData"],
    classification: "cache-helper",
    reason: "Reads artifacts from shared and both page entries for question-map refreshes.",
  },
  "features/issue/issue-field-looks.ts#cachedIssueDetail": {
    allowedCallees: ["getQueryData"],
    classification: "cache-helper",
    reason: "Reads issue detail from shared and both page entries for optimistic field looks.",
  },

  // Cache writers (exact keys — must reach both page entries and keep each entry's count)
  "api/issue-cache.ts#mergeIssue": {
    allowedCallees: ["setQueryData"],
    classification: "writer-exact",
    reason: "Merges PATCH fields across shared and both page entries, keeping each count.",
  },
  "features/issue/useIssueComponents.ts#useIssueComponents": {
    allowedCallees: ["getQueryData", "setQueryData", "invalidateQueries"],
    classification: "writer-exact",
    reason: "Optimistic components write and rollback reach shared and both page entries.",
  },

  // Cache invalidators (prefix keys — already reach shared and both page entries)
  "api/issue-cache.ts#landIssueWrite": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason: "Prefix invalidation of ['issue', key] reaches shared and both page entries.",
  },
  "features/artifacts/ArtifactUpload.tsx#refreshOwnerArtifacts": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason: "Prefix invalidation of ['issue', owner.issue] reaches shared and both page entries.",
  },
  "features/conversation/held-sends.ts#refreshAfter": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason:
      "Prefix invalidation of ['issue', owner.issueKey] reaches shared and both page entries.",
  },
  "features/doc/ApprovalChip.tsx#ApprovalChip": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason: "Prefix invalidation of ['issue', key] reaches shared and both page entries.",
  },
  "features/inbox/ApprovalRequestReview.tsx#invalidateRequestReviewReads": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason:
      "Prefix invalidation of ['issue', ask.issue_key] and each reviewed document's issue reaches shared and both page entries.",
  },
  "features/inbox/owner-reads.ts#invalidateOwnerReads": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason: "Prefix invalidation of ['issue', ask.issue_key] reaches shared and both page entries.",
  },
  "features/issue/IssueHeader.tsx#IssueHeader": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason: "Prefix invalidation of ['issue', issue.key] reaches shared and both page entries.",
  },
  "features/issue/issue-field-writes.ts#readAgain": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason: "Prefix invalidation of ['issue', issueKey] reaches shared and both page entries.",
  },
  "features/margin/useMarginItems.ts#useMarginItems": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason: "Prefix invalidation of ['issue', owner.key] reaches shared and both page entries.",
  },
  "features/issue/parent-status/useParentStatusMove.ts#readChangedAgain": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason: "Prefix invalidation of ['issue', entry.key] reaches shared and both page entries.",
  },
  "features/issue/parent-status/useParentStatusMove.ts#landStatusChange": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason:
      "Prefix invalidation of ['issue'] / ['issue', entry.key] reaches shared and both page entries.",
  },
  "features/priorities/IssuePriorityLine.tsx#IssuePriorityLine": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason: "Prefix invalidation of ['issue'] reaches shared and both page entries.",
  },
  "features/project/issues-table-actions.ts#useIssueTableActions": {
    allowedCallees: ["invalidateQueries"],
    classification: "writer-prefix",
    reason: "Prefix invalidation of ['issue'] reaches shared and both page entries.",
  },
};

function enclosingName(node: ts.Node): string {
  for (
    let current: ts.Node | undefined = node.parent;
    current !== undefined;
    current = current.parent
  ) {
    if (ts.isFunctionDeclaration(current) && current.name !== undefined) {
      return current.name.text;
    }
    if (ts.isMethodDeclaration(current) && ts.isIdentifier(current.name)) {
      return current.name.text;
    }
    if (
      (ts.isArrowFunction(current) || ts.isFunctionExpression(current)) &&
      ts.isVariableDeclaration(current.parent) &&
      ts.isIdentifier(current.parent.name)
    ) {
      // Only treat top-level / named function variables as enclosing, not tiny inline callbacks
      // when nested inside a named function.
      let ancestor: ts.Node | undefined = current.parent.parent;
      let insideNamedFunction = false;
      while (ancestor !== undefined) {
        if (ts.isFunctionDeclaration(ancestor) && ancestor.name !== undefined) {
          insideNamedFunction = true;
          break;
        }
        ancestor = ancestor.parent;
      }
      if (!insideNamedFunction) return current.parent.name.text;
    }
  }
  return "<top-level>";
}

function isIssueKeyExpr(expr: ts.Expression, issueKeyVars: ReadonlySet<string>): boolean {
  if (
    ts.isAsExpression(expr) ||
    ts.isSatisfiesExpression(expr) ||
    ts.isParenthesizedExpression(expr)
  ) {
    return isIssueKeyExpr(expr.expression, issueKeyVars);
  }
  if (ts.isArrayLiteralExpression(expr) && expr.elements.length > 0) {
    const first = expr.elements[0];
    return first !== undefined && ts.isStringLiteral(first) && first.text === "issue";
  }
  if (ts.isIdentifier(expr) && issueKeyVars.has(expr.text)) {
    return true;
  }
  if (
    ts.isPropertyAccessExpression(expr) &&
    expr.name.text === "queryKey" &&
    ts.isIdentifier(expr.expression) &&
    issueKeyVars.has(expr.expression.text)
  ) {
    return true;
  }
  if (ts.isCallExpression(expr)) {
    const callee = ts.isIdentifier(expr.expression) ? expr.expression.text : undefined;
    if (
      callee === "issueDetailKeys" ||
      callee === "issuePageQueryKey" ||
      callee === "reviewReadKeys" ||
      callee === "ownerReadKeys"
    ) {
      return true;
    }
  }
  return false;
}

function collectIssueKeyVars(sourceFile: ts.SourceFile): Set<string> {
  const vars = new Set<string>();
  const visit = (node: ts.Node): void => {
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.initializer !== undefined
    ) {
      const init = node.initializer;
      if (isIssueKeyExpr(init, vars)) {
        vars.add(node.name.text);
      } else if (
        ts.isCallExpression(init) &&
        ts.isIdentifier(init.expression) &&
        (init.expression.text === "issueQuery" ||
          init.expression.text === "issuePageQuery" ||
          init.expression.text === "issueDetailKeys")
      ) {
        vars.add(node.name.text);
      }
    }
    if (ts.isForOfStatement(node) && isIssueKeyExpr(node.expression, vars)) {
      if (ts.isVariableDeclarationList(node.initializer)) {
        for (const decl of node.initializer.declarations) {
          if (ts.isIdentifier(decl.name)) vars.add(decl.name.text);
          if (ts.isArrayBindingPattern(decl.name)) {
            const first = decl.name.elements[0];
            if (first !== undefined && ts.isBindingElement(first) && ts.isIdentifier(first.name)) {
              vars.add(first.name.text);
            }
          }
        }
      }
    }
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      (node.expression.name.text === "map" || node.expression.name.text === "flatMap") &&
      isIssueKeyExpr(node.expression.expression, vars)
    ) {
      const callback = node.arguments[0];
      if (
        callback !== undefined &&
        (ts.isArrowFunction(callback) || ts.isFunctionExpression(callback))
      ) {
        const param = callback.parameters[0];
        if (param !== undefined && ts.isIdentifier(param.name)) vars.add(param.name.text);
      }
    }
    // An array an issue key is pushed onto (`keys.push(["issue", key])`) holds that key, so a
    // loop over it binds one (the `for … of` rule above).
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      node.expression.name.text === "push" &&
      ts.isIdentifier(node.expression.expression) &&
      node.arguments.some((arg) => isIssueKeyExpr(arg, vars))
    ) {
      vars.add(node.expression.expression.text);
    }
    ts.forEachChild(node, visit);
  };
  visit(sourceFile);
  return vars;
}

function queryKeyArgOf(
  call: ts.CallExpression,
  method: "getQueryData" | "invalidateQueries" | "setQueryData"
): ts.Expression | undefined {
  const first = call.arguments[0];
  if (first === undefined) return undefined;
  if (method !== "invalidateQueries") return first;
  if (!ts.isObjectLiteralExpression(first)) return undefined;
  for (const prop of first.properties) {
    if (
      ts.isPropertyAssignment(prop) &&
      ts.isIdentifier(prop.name) &&
      prop.name.text === "queryKey"
    ) {
      return prop.initializer;
    }
    if (ts.isShorthandPropertyAssignment(prop) && prop.name.text === "queryKey") {
      return prop.name;
    }
  }
  return undefined;
}

function walkIssueCacheSites(): CallSite[] {
  const sites: CallSite[] = [];
  for (const full of listFiles(WEB_SRC, WEB_SRC, [])) {
    const rel = relative(WEB_SRC, full).replace(/\\/g, "/");
    const sourceText = readFileSync(full, "utf8");
    const sourceFile = ts.createSourceFile(
      rel,
      sourceText,
      ts.ScriptTarget.Latest,
      true,
      rel.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
    );
    const issueKeyVars = collectIssueKeyVars(sourceFile);

    const visit = (node: ts.Node): void => {
      if (ts.isCallExpression(node)) {
        const expr = node.expression;
        let callee: CallKind | undefined;

        if (ts.isIdentifier(expr)) {
          if (
            expr.text === "issueQuery" ||
            expr.text === "issuePageQuery" ||
            expr.text === "useIssueRead" ||
            expr.text === "useIssueDetail"
          ) {
            callee = expr.text;
          }
        } else if (ts.isPropertyAccessExpression(expr)) {
          const prop = expr.name.text;
          if (
            prop === "getIssue" &&
            ts.isIdentifier(expr.expression) &&
            expr.expression.text === "api"
          ) {
            callee = "api.getIssue";
          } else if (
            prop === "setQueryData" ||
            prop === "getQueryData" ||
            prop === "invalidateQueries"
          ) {
            const keyArg = queryKeyArgOf(node, prop);
            if (keyArg !== undefined && isIssueKeyExpr(keyArg, issueKeyVars)) {
              callee = prop;
            }
          }
        }

        if (callee !== undefined) {
          const { line } = sourceFile.getLineAndCharacterOfPosition(node.getStart(sourceFile));
          sites.push({
            callee,
            enclosing: enclosingName(node),
            file: rel,
            line: line + 1,
          });
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sourceFile);
  }
  return sites;
}

describe("IssueCacheReaderWriterInventory", () => {
  test("every issue-cache reader and writer call site is classified and uses its required form", () => {
    const sites = walkIssueCacheSites();
    const unclassified: string[] = [];
    const wrongCallee: string[] = [];
    const seen = new Set<string>();

    for (const site of sites) {
      const id = `${site.file}#${site.enclosing}`;
      seen.add(id);
      const entry = INVENTORY[id];
      if (entry === undefined) {
        unclassified.push(`${id} (line ${site.line}): ${site.callee}`);
        continue;
      }
      if (!entry.allowedCallees.includes(site.callee)) {
        wrongCallee.push(
          `${id} (line ${site.line}) [${entry.classification}]: found ${site.callee}, expected one of [${entry.allowedCallees.join(", ")}]`
        );
      }
    }

    expect(unclassified, "Unclassified issue-cache call sites").toEqual([]);
    expect(
      Object.keys(INVENTORY).filter((id) => !seen.has(id)),
      "Inventory rows the walk no longer finds"
    ).toEqual([]);
    expect(
      wrongCallee,
      "Call sites using the wrong query/read helper for their classification"
    ).toEqual([]);
  });

  test("classified readers send their required form and read their required cache entry", async () => {
    const calls: { key: string; form: string | undefined }[] = [];
    const getIssue = spyOn(api, "getIssue").mockImplementation(async (key, options) => {
      calls.push({ form: options?.referenced_by_count, key });
      return {
        ...fixture,
        key,
        referenced_by_count:
          options?.referenced_by_count === "stored"
            ? 33
            : options?.referenced_by_count === "stored_or_live"
              ? 22
              : 11,
      };
    });

    try {
      // 1. Inside today's page (stored_or_live): reads page entry for its own issue, shared entry for another.
      const todayClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const todayHook = renderHook(
        () => ({
          other: useIssueRead("CORE-9"),
          own: useIssueRead("CORE-1"),
        }),
        {
          wrapper: ({ children }: { children: ReactNode }) =>
            createElement(
              QueryClientProvider,
              { client: todayClient },
              createElement(
                IssuePageReadContext.Provider,
                { value: { form: "stored_or_live", key: "CORE-1" } },
                children
              )
            ),
        }
      );
      await waitFor(() => {
        expect(todayHook.result.current.own.data?.referenced_by_count).toBe(22);
        expect(todayHook.result.current.other.data?.referenced_by_count).toBe(11);
      });
      expect(
        todayClient.getQueryData<IssueDetails>(["issue", "CORE-1", "page", "stored_or_live"])
          ?.referenced_by_count
      ).toBe(22);
      expect(todayClient.getQueryData(["issue", "CORE-1"])).toBeUndefined();
      expect(todayClient.getQueryData<IssueDetails>(["issue", "CORE-9"])?.referenced_by_count).toBe(
        11
      );
      todayHook.unmount();

      // 2. Inside the new page (stored): reads page entry for its own issue, shared entry for another.
      const newClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const newHook = renderHook(
        () => ({
          other: useIssueRead("CORE-9"),
          own: useIssueRead("CORE-1"),
        }),
        {
          wrapper: ({ children }: { children: ReactNode }) =>
            createElement(
              QueryClientProvider,
              { client: newClient },
              createElement(
                IssuePageReadContext.Provider,
                { value: { form: "stored", key: "CORE-1" } },
                children
              )
            ),
        }
      );
      await waitFor(() => {
        expect(newHook.result.current.own.data?.referenced_by_count).toBe(33);
        expect(newHook.result.current.other.data?.referenced_by_count).toBe(11);
      });
      expect(
        newClient.getQueryData<IssueDetails>(["issue", "CORE-1", "page", "stored"])
          ?.referenced_by_count
      ).toBe(33);
      expect(newClient.getQueryData(["issue", "CORE-1"])).toBeUndefined();
      expect(newClient.getQueryData<IssueDetails>(["issue", "CORE-9"])?.referenced_by_count).toBe(
        11
      );
      newHook.unmount();

      // 3. Outside the pages (no context): sends no count form and reads the shared entry.
      const outsideClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const outsideHook = renderHook(() => useIssueRead("CORE-1"), {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(QueryClientProvider, { client: outsideClient }, children),
      });
      await waitFor(() => expect(outsideHook.result.current.data?.referenced_by_count).toBe(11));
      expect(
        outsideClient.getQueryData<IssueDetails>(["issue", "CORE-1"])?.referenced_by_count
      ).toBe(11);
      expect(outsideClient.getQueryData(["issue", "CORE-1", "page", "stored"])).toBeUndefined();
      expect(
        outsideClient.getQueryData(["issue", "CORE-1", "page", "stored_or_live"])
      ).toBeUndefined();
      outsideHook.unmount();

      // 4. App shell recents hook: sends stored_or_live on today's page, stored on the new page,
      // and sends no issue read on another address.
      const recentsTodayClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      recentsTodayClient.setQueryData(["whoami"], {
        event_head: "0",
        kind: "user",
        login: "alice",
      });
      const recentsToday = renderHook(() => useRecordRecents(), {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(
            MemoryRouter,
            { initialEntries: ["/issues/CORE-1"] },
            createElement(QueryClientProvider, { client: recentsTodayClient }, children)
          ),
      });
      await waitFor(() =>
        expect(
          recentsTodayClient.getQueryData<IssueDetails>([
            "issue",
            "CORE-1",
            "page",
            "stored_or_live",
          ])?.referenced_by_count
        ).toBe(22)
      );
      expect(recentsTodayClient.getQueryData(["issue", "CORE-1"])).toBeUndefined();
      recentsToday.unmount();

      const recentsNewClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      recentsNewClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
      const recentsNew = renderHook(() => useRecordRecents(), {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(
            MemoryRouter,
            { initialEntries: ["/issues/CORE-1?issue_page=new"] },
            createElement(QueryClientProvider, { client: recentsNewClient }, children)
          ),
      });
      await waitFor(() =>
        expect(
          recentsNewClient.getQueryData<IssueDetails>(["issue", "CORE-1", "page", "stored"])
            ?.referenced_by_count
        ).toBe(33)
      );
      expect(recentsNewClient.getQueryData(["issue", "CORE-1"])).toBeUndefined();
      recentsNew.unmount();

      const callsBeforeOther = calls.length;
      const recentsOtherClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      recentsOtherClient.setQueryData(["whoami"], {
        event_head: "0",
        kind: "user",
        login: "alice",
      });
      const recentsOther = renderHook(() => useRecordRecents(), {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(
            MemoryRouter,
            { initialEntries: ["/"] },
            createElement(QueryClientProvider, { client: recentsOtherClient }, children)
          ),
      });
      expect(calls.length).toBe(callsBeforeOther);
      recentsOther.unmount();
    } finally {
      getIssue.mockRestore();
    }
  });

  function seedThreeEntries(client: QueryClient, patch: Partial<IssueDetails> = {}): void {
    client.setQueryData<IssueDetails>(["issue", fixture.key], {
      ...fixture,
      ...patch,
      referenced_by_count: 11,
    });
    client.setQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"], {
      ...fixture,
      ...patch,
      referenced_by_count: null,
    });
    client.setQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"], {
      ...fixture,
      ...patch,
      referenced_by_count: 22,
    });
  }

  test("mergeIssue reaches shared and both page entries and keeps each entry's own referenced_by_count", () => {
    const client = new QueryClient();
    seedThreeEntries(client, { title: "Before" });

    mergeIssue(client, { ...fixture, title: "After" });

    expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.title).toBe("After");
    expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.referenced_by_count).toBe(11);
    expect(client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])?.title).toBe(
      "After"
    );
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])
        ?.referenced_by_count
    ).toBeNull();
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])?.title
    ).toBe("After");
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
        ?.referenced_by_count
    ).toBe(22);
  });

  test("landIssueWrite merges across shared and both page entries keeping each count, and invalidates all three when answer is null", () => {
    const client = new QueryClient();
    seedThreeEntries(client, { title: "Before" });

    landIssueWrite(client, fixture.key, { ...fixture, title: "Landed" });
    expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.title).toBe("Landed");
    expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.referenced_by_count).toBe(11);
    expect(client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])?.title).toBe(
      "Landed"
    );
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])
        ?.referenced_by_count
    ).toBeNull();
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])?.title
    ).toBe("Landed");
    expect(
      client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
        ?.referenced_by_count
    ).toBe(22);

    landIssueWrite(client, fixture.key, null);
    expect(client.getQueryState(["issue", fixture.key])?.isInvalidated).toBe(true);
    expect(client.getQueryState(["issue", fixture.key, "page", "stored"])?.isInvalidated).toBe(
      true
    );
    expect(
      client.getQueryState(["issue", fixture.key, "page", "stored_or_live"])?.isInvalidated
    ).toBe(true);
  });

  test("useIssueComponents optimistic write and rollback reach shared and both page entries and keep each count", async () => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    seedThreeEntries(client);
    const tree: ArchitectureTree = {
      components: [],
      not_architectural: [],
      retired_links: [],
      sources: [],
      totals: {
        components_without_work: 0,
        issues_done: 0,
        issues_total: 1,
        not_architectural: 0,
        retired_links: 0,
        unassigned: 1,
      },
      unassigned: [{ key: fixture.key, status: fixture.status, title: fixture.title }],
    };
    client.setQueryData(["architecture", fixture.project], tree);

    const save = Promise.withResolvers<never>();
    const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);

    const hook = renderHook(
      () =>
        useIssueComponents({
          key: fixture.key,
          project: fixture.project,
          status: fixture.status,
          title: fixture.title,
        }),
      {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(QueryClientProvider, { client }, children),
      }
    );

    try {
      let resultPromise: Promise<boolean> | undefined;
      await act(async () => {
        resultPromise = hook.result.current.submit({ mode: "none", reason: "Not arch" });
      });

      // Optimistic write updated all three entries while keeping each entry's own count.
      await waitFor(() => {
        expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.components?.mode).toBe(
          "none"
        );
        expect(
          client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])?.components
            ?.mode
        ).toBe("none");
        expect(
          client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
            ?.components?.mode
        ).toBe("none");
      });
      expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.referenced_by_count).toBe(
        11
      );
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])
          ?.referenced_by_count
      ).toBeNull();
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
          ?.referenced_by_count
      ).toBe(22);

      // Simulate a backlink count arriving on the new page while the components write is in flight.
      client.setQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"], (current) =>
        current === undefined ? undefined : { ...current, referenced_by_count: 33 }
      );

      // Fail the write with a terminal refusal and verify rollback restores components on all three
      // while keeping each entry's own referenced_by_count.
      await act(async () => {
        save.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "Issue is closed" }));
        await resultPromise;
      });

      expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.components).toEqual(
        fixture.components
      );
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])?.components
      ).toEqual(fixture.components);
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
          ?.components
      ).toEqual(fixture.components);
      expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.referenced_by_count).toBe(
        11
      );
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"])
          ?.referenced_by_count
      ).toBe(33);
      expect(
        client.getQueryData<IssueDetails>(["issue", fixture.key, "page", "stored_or_live"])
          ?.referenced_by_count
      ).toBe(22);
    } finally {
      hook.unmount();
      patchIssue.mockRestore();
    }
  });

  test("issue-field-looks (cacheOf, cachedLook, shownOn, answeredLooks) handles shared and both page entries and keeps each count", () => {
    expect(cacheOf(["issue", "CORE-1"])).toBe("detail");
    expect(cacheOf(["issue", "CORE-1", "page", "stored"])).toBe("detail");
    expect(cacheOf(["issue", "CORE-1", "page", "stored_or_live"])).toBe("detail");
    expect(cacheOf(["issue", "CORE-1", "coverage"])).toBeUndefined();
    expect(cacheOf(["issue", "CORE-1", "references"])).toBeUndefined();

    const client = new QueryClient();
    // Only the new page entry is cached: cachedLook still finds the issue's priority.
    client.setQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"], {
      ...fixture,
      priority: 1,
      referenced_by_count: null,
      resolved_priority: 1,
    });
    expect(
      cachedLook(client, { field: "priority", issueKey: fixture.key, value: 0 })?.fields.priority
    ).toBe(1);

    // shownOn applies a field pick to shared and both page entries without altering referenced_by_count.
    seedThreeEntries(client, { priority: 2, resolved_priority: 2 });
    const showing = [
      {
        field: "priority" as const,
        issueKey: fixture.key,
        look: {
          fields: { priority: 0 as const, priority_from: null, resolved_priority: 0 as const },
        },
      },
    ];
    for (const [key, expectedCount] of [
      [["issue", fixture.key], 11],
      [["issue", fixture.key, "page", "stored"], null],
      [["issue", fixture.key, "page", "stored_or_live"], 22],
    ] as const) {
      const before = client.getQueryData<IssueDetails>(key);
      const after = shownOn(client, key, before, showing) as IssueDetails;
      expect(after.priority).toBe(0);
      expect(after.referenced_by_count).toBe(expectedCount);
      expect(answeredLooks(key, after).get(fixture.key)?.fields.priority).toBe(0);
    }
  });

  test("event-refresh cachedIssueDocumentIds finds documents cached only in a page entry", () => {
    const client = new QueryClient();
    const docId = "art-spec-page-only";
    client.setQueryData<IssueDetails>(["issue", fixture.key, "page", "stored"], {
      ...fixture,
      artifacts: [{ ...specArtifact, id: docId }],
      referenced_by_count: 7,
    });
    client.setQueryData(["references", "questions", docId], { document: docId, questions: [] });

    refreshQueries(
      client,
      unknownEventTargets({
        issue_key: fixture.key,
        payload: {},
        type: "future.issue_document_event",
      })
    );
    expect(client.getQueryState(["references", "questions", docId])?.isInvalidated).toBe(true);
  });

  test("the Inbox's thread body sends no referenced_by_count parameter of any value", async () => {
    // The issue read is answered where it reaches the network, so the request is read as the
    // thread body sent it, whatever helper built it.
    const issueReads: URL[] = [];
    answerRequests(
      http.get("/api/v1/issues/:key", ({ request }) => {
        issueReads.push(new URL(request.url));
        return Response.json(fixture);
      })
    );
    const getComment = spyOn(api, "getComment").mockImplementation(async (id) => ({
      comment: { ...comment, id },
      replies: [],
    }));
    const listIssueMessages = spyOn(api, "listIssueMessages").mockResolvedValue([]);
    const onIssue = { issue: { key: fixture.key, title: fixture.title } };

    try {
      for (const thread of [
        replyRow("comment-1", onIssue),
        replyRow("message-1", {
          ...onIssue,
          kind: "message",
          ref: `/issues/${fixture.key}?message=message-1`,
        }),
      ]) {
        const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
        client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
        const readsBefore = issueReads.length;
        render(
          createElement(
            MemoryRouter,
            null,
            createElement(QueryClientProvider, { client }, createElement(ThreadBody, { thread }))
          )
        );
        try {
          await waitFor(() =>
            expect(client.getQueryData<IssueDetails>(["issue", fixture.key])?.key).toBe(fixture.key)
          );
          expect(
            issueReads.length,
            `the ${thread.kind} thread body sent no read of ${fixture.key}`
          ).toBeGreaterThan(readsBefore);
          expect(
            client
              .getQueryCache()
              .findAll({ queryKey: ["issue", fixture.key, "page"] })
              .map((query) => query.queryKey),
            `the ${thread.kind} thread body filled an issue page's cache entry`
          ).toEqual([]);
        } finally {
          cleanup();
        }
      }
      expect(
        issueReads
          .filter((url) => url.searchParams.has("referenced_by_count"))
          .map((url) => `${url.pathname}${url.search}`),
        "the Inbox's thread body sent its issue read with a referenced_by_count parameter"
      ).toEqual([]);
    } finally {
      getComment.mockRestore();
      listIssueMessages.mockRestore();
    }
  });
});

test("issueQuery sends no count form", async () => {
  const urls: string[] = [];
  const fetchSpy = spyOn(globalThis, "fetch").mockImplementation((async (
    input: RequestInfo | URL
  ) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    urls.push(url);
    return new Response(JSON.stringify(fixture), {
      headers: { "content-type": "application/json" },
      status: 200,
    });
  }) as typeof fetch);

  try {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    await client.fetchQuery(issueQuery("CORE-1"));
    await client.fetchQuery(issuePageQuery("CORE-1", "stored"));
    await client.fetchQuery(issuePageQuery("CORE-1", "stored_or_live"));

    expect(urls).toHaveLength(3);
    const parsed = urls.map((raw) => new URL(raw, "http://localhost"));
    expect(parsed[0]?.pathname).toBe("/api/v1/issues/CORE-1");
    expect(parsed[0]?.searchParams.has("referenced_by_count")).toBe(false);
    expect(parsed[1]?.pathname).toBe("/api/v1/issues/CORE-1");
    expect(parsed[1]?.searchParams.get("referenced_by_count")).toBe("stored");
    expect(parsed[2]?.pathname).toBe("/api/v1/issues/CORE-1");
    expect(parsed[2]?.searchParams.get("referenced_by_count")).toBe("stored_or_live");
  } finally {
    fetchSpy.mockRestore();
  }
});
