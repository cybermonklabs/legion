import { QueryObserver, type QueryClient, useQuery } from "@tanstack/react-query";
import { createElement } from "react";

import { issueDecisionsQuery, staleSpecBlocks } from "../features/doc/spec-marks";
import { EVENT_FRESH } from "../features/refs/reference-target";
import { useEventFeed } from "./event-feed";
import { issueDocumentAsksQuery, whoAmIQuery } from "./queries";
import { owesRefresh } from "./query-refresh";
import type { AskWithTrees, IssueDecisions } from "./types";

interface PairInput {
  readonly issue: string;
  readonly document: string;
  readonly eventFresh: boolean;
}

export interface ScopedSnapshot {
  readonly asks: AskWithTrees[] | undefined;
  readonly decisions: IssueDecisions | undefined;
  readonly staleBlocks: string[];
  readonly queries: readonly {
    queryKey: readonly unknown[];
    queryHash: string;
    fetchStatus: string;
    status: string;
    isInvalidated: boolean;
    owed: boolean;
  }[];
}

interface ScopedReadDiagnostic {
  mount(input: PairInput): void;
  enableMargin(): void;
  enableMarginAsks(): void;
  enableMarginAfterInvalidation(): void;
  snapshot(): ScopedSnapshot | null;
  stop(): void;
}

declare global {
  interface Window {
    __i7396Scoped?: ScopedReadDiagnostic;
  }
}

export function installScopedReadDiagnostic(client: QueryClient): void {
  let pair: PairInput | undefined;
  let close: (() => void)[] = [];
  let enable: (() => void) | undefined;
  let enableAsks: (() => void) | undefined;
  let enableAfterInvalidation = false;
  const invalidated = new Set<string>();
  const record = (kind: string, detail: unknown) => window.__i7396ScopedRecord?.(kind, detail);
  const snapshot = (): ScopedSnapshot | null => {
    if (pair === undefined) return null;
    const asksKey = issueDocumentAsksQuery(pair.issue, pair.document).queryKey;
    const decisionsKey = issueDecisionsQuery(pair.issue, true, "spec-marks").queryKey;
    const decisions = client.getQueryData<IssueDecisions>(decisionsKey);
    return {
      asks: client.getQueryData<AskWithTrees[]>(asksKey),
      decisions,
      staleBlocks: staleSpecBlocks(decisions),
      queries: [asksKey, decisionsKey].flatMap((queryKey) => {
        const query = client.getQueryCache().find({ exact: true, queryKey });
        return query === undefined ? [] : [{
          queryKey,
          queryHash: query.queryHash,
          fetchStatus: query.state.fetchStatus,
          status: query.state.status,
          isInvalidated: query.state.isInvalidated,
          owed: owesRefresh(client, query),
        }];
      }),
    };
  };
  const draw = () => {
    const output = document.getElementById("i7396-scoped-data");
    if (output !== null) output.textContent = JSON.stringify(snapshot());
  };
  client.getQueryCache().subscribe((event) => {
    const query = event.query;
    if (pair === undefined || pair.issue !== query.queryKey[1]) return;
    if (enableAfterInvalidation && event.type === "updated" && event.action.type === "invalidate") {
      invalidated.add(String(query.queryKey[0]));
      if (invalidated.has("asks") && invalidated.has("decisions")) {
        enableAfterInvalidation = false;
        window.setTimeout(() => enable?.(), 98);
      }
    }
  });
  window.__i7396Scoped = {
    mount(input) {
      if (pair !== undefined) throw new Error("The scoped pair is already mounted.");
      pair = input;
      const freshness = input.eventFresh ? EVENT_FRESH : undefined;
      const editorAsks = new QueryObserver(client, issueDocumentAsksQuery(input.issue, input.document));
      const editorDecisions = new QueryObserver(client, issueDecisionsQuery(input.issue, true, "spec-marks"));
      const marginAsks = new QueryObserver(client, {
        ...issueDocumentAsksQuery(input.issue, input.document),
        ...freshness,
        enabled: false,
      });
      const marginDecisions = new QueryObserver(client, {
        ...issueDecisionsQuery(input.issue, false, "spec-marks"),
        ...freshness,
      });
      record("mount-editor-and-disabled-margin", input);
      close = [
        editorAsks.subscribe(draw),
        editorDecisions.subscribe(draw),
        marginAsks.subscribe(draw),
        marginDecisions.subscribe(draw),
      ];
      enableAsks = () => {
        record("enable-margin-asks", snapshot());
        marginAsks.setOptions({
          ...issueDocumentAsksQuery(input.issue, input.document),
          ...freshness,
          enabled: true,
        });
        draw();
      };
      enable = () => {
        record("enable-margin", snapshot());
        enableAsks?.();
        marginDecisions.setOptions({
          ...issueDecisionsQuery(input.issue, true, "spec-marks"),
          ...freshness,
        });
        draw();
      };
      draw();
    },
    enableMargin() {
      if (enable === undefined) throw new Error("Mount the scoped pair before enabling its margin.");
      enable();
    },
    enableMarginAsks() {
      if (enableAsks === undefined) throw new Error("Mount the scoped pair before enabling its margin asks.");
      enableAsks();
    },
    enableMarginAfterInvalidation() {
      invalidated.clear();
      enableAfterInvalidation = true;
      record("arm-margin-after-both-invalidations", snapshot());
    },
    snapshot,
    stop() {
      for (const stop of close) stop();
      close = [];
      enable = undefined;
      enableAsks = undefined;
      pair = undefined;
      draw();
    },
  };
}

function ScopedReadFeed() {
  useEventFeed();
  return createElement("pre", { id: "i7396-scoped-data", "data-testid": "i7396-scoped-data" }, "ready");
}

export default function ScopedReadDiagnosticPage() {
  const identity = useQuery(whoAmIQuery());
  return identity.isSuccess ? createElement(ScopedReadFeed) : createElement("pre", null, identity.status);
}
