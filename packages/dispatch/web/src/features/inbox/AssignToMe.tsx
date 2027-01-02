import type { CardHeaderNote, CardHeaderPress } from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { inboxKey } from "../../api/queries";
import { readOut } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type { MoreRowProps } from "../../components/BarAction";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { armHeldClick, useHeldThroughAnswer } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { type IssueAssigneeWrite, useIssueAssignee } from "../issue/useIssueAssignee";
import { useInboxWrites } from "./ask-writes";
import { useRefusalNote } from "./refusal-note";

type AssignShown = Readonly<Pick<IssueAssigneeWrite, "error" | "failed" | "pending">> & {
  readonly retryable: boolean;
};

const NOTHING_SAVED: AssignShown = {
  error: undefined,
  failed: false,
  pending: false,
  retryable: false,
};

const SAVING: AssignShown = {
  error: undefined,
  failed: false,
  pending: true,
  retryable: false,
};

export const ASSIGN_MARK = { "data-inbox-assign": "" } as const;

export interface AskAssignWrite extends AssignShown {
  readonly discard: (() => void) | undefined;
  readonly retry: (() => void) | undefined;
  readonly submit: (viewer: string) => void;
}

export interface AskAssignWrites {
  readonly draw: (askId: string, issueKey: string) => () => void;
  readonly live: ReadonlySet<string>;
  readonly of: (askId: string) => AskAssignWrite;
  readonly out: ReadonlySet<string>;
  readonly pressOf: (askId: string) => WritePress;
}

export const AskAssignWritesContext = createContext<AskAssignWrites | undefined>(undefined);

export function useAskAssign(askId: string): AskAssignWrite {
  return useInboxWrites(AskAssignWritesContext).of(askId);
}

interface AssignEntry {
  readonly issueKey: string;
  readonly shown: AssignShown;
}

export function AskAssignWritesProvider({ children }: { children: ReactNode }): ReactNode {
  const [entries, setEntries] = useState<ReadonlyMap<string, AssignEntry>>(() => new Map());
  const [drawn] = useState(() => new Map<string, number>());
  const [made] = useState(() => new Map<string, RefObject<IssueAssigneeWrite>>());
  const [pressed] = useState(() => new Map<string, WritePress>());
  const update = useCallback(
    (askId: string, change: (entry: AssignEntry) => AssignEntry) => {
      const controlDrawn = drawn.has(askId);
      setEntries((current) => {
        const entry = current.get(askId);
        if (entry === undefined) return current;
        const next = change(entry);
        const kept = controlDrawn || next.shown.pending || next.shown.failed;
        if (kept && next === entry) return current;
        const changed = new Map(current);
        if (kept) changed.set(askId, next);
        else changed.delete(askId);
        return changed;
      });
    },
    [drawn]
  );
  const draw = useCallback(
    (askId: string, issueKey: string) => {
      const controls = drawn.get(askId) ?? 0;
      drawn.set(askId, controls + 1);
      if (controls === 0) {
        setEntries((current) =>
          current.has(askId)
            ? current
            : new Map(current).set(askId, { issueKey, shown: NOTHING_SAVED })
        );
      }
      return () => {
        const left = (drawn.get(askId) ?? 0) - 1;
        if (left > 0) {
          drawn.set(askId, left);
          return;
        }
        drawn.delete(askId);
        update(askId, (entry) => entry);
      };
    },
    [drawn, update]
  );
  const report = useCallback(
    (askId: string, shown: AssignShown) =>
      update(askId, (entry) =>
        entry.shown.error === shown.error &&
        entry.shown.failed === shown.failed &&
        entry.shown.pending === shown.pending &&
        entry.shown.retryable === shown.retryable
          ? entry
          : { ...entry, shown }
      ),
    [update]
  );
  const writes = useMemo<AskAssignWrites>(() => {
    const out = new Set<string>();
    const live = new Set<string>();
    for (const [askId, { shown }] of entries) {
      if (shown.pending) out.add(askId);
      if (shown.pending || shown.failed) live.add(askId);
    }
    const writeOf = (askId: string): IssueAssigneeWrite => {
      const write = made.get(askId)?.current;
      if (write === undefined) {
        throw new Error(`Assign to me of ${askId} was pressed before the Inbox drew its write`);
      }
      return write;
    };
    return {
      draw,
      live,
      of: (askId) => {
        const shown = entries.get(askId)?.shown ?? NOTHING_SAVED;
        return {
          ...shown,
          discard: shown.failed ? () => writeOf(askId).discard?.() : undefined,
          retry: shown.retryable
            ? () => {
                const retry = writeOf(askId).retry;
                if (retry === undefined) return;
                pressed.set(askId, pressOfWrite());
                retry();
                update(askId, (entry) => ({ ...entry, shown: SAVING }));
              }
            : undefined,
          submit: (viewer) => {
            pressed.set(askId, pressOfWrite());
            writeOf(askId).submit(viewer);
            update(askId, (entry) => ({ ...entry, shown: SAVING }));
          },
        };
      },
      out,
      pressOf: (askId) => pressed.get(askId) ?? null,
    };
  }, [draw, entries, made, pressed, update]);
  return (
    <>
      {[...entries].map(([askId, { issueKey }]) => (
        <AssignWrite
          askId={askId}
          issueKey={issueKey}
          key={askId}
          made={made}
          pressed={pressed}
          report={report}
        />
      ))}
      <AskAssignWritesContext value={writes}>{children}</AskAssignWritesContext>
    </>
  );
}

function AssignWrite({
  askId,
  issueKey,
  made,
  pressed,
  report,
}: {
  askId: string;
  issueKey: string;
  made: Map<string, RefObject<IssueAssigneeWrite>>;
  pressed: Map<string, WritePress>;
  report: (askId: string, shown: AssignShown) => void;
}): ReactNode {
  const write = useIssueAssignee(issueKey, null);
  const latest = useRef(write);
  useLayoutEffect(() => {
    latest.current = write;
  });
  useLayoutEffect(() => {
    made.set(askId, latest);
    return () => {
      made.delete(askId);
    };
  }, [askId, made]);
  const client = useQueryClient();
  const [, holdThrough] = useReadBound(inboxKey);
  const [landing, setLanding] = useState({ pending: write.pending, reading: false });
  if (landing.pending !== write.pending) {
    setLanding({ pending: write.pending, reading: landing.pending && !write.failed });
  }
  const { reading } = landing;
  useLayoutEffect(() => {
    if (!reading) return;
    const done = () => setLanding((current) => ({ ...current, reading: false }));
    const reads = client
      .getQueryCache()
      .findAll({ queryKey: inboxKey, type: "active" })
      .flatMap((query) => readOut(client, query.queryKey) ?? []);
    if (reads.length === 0) {
      done();
      return;
    }
    void holdThrough(Promise.all(reads), pressed.get(askId) ?? null).then(done);
  }, [askId, client, holdThrough, pressed, reading]);
  const { error, failed } = write;
  const pending = write.pending || reading;
  const retryable = write.retry !== undefined;
  useLayoutEffect(() => {
    report(askId, { error, failed, pending, retryable });
  }, [askId, error, failed, pending, report, retryable]);
  return null;
}

export type AssignFacts = { askId: string; issueKey: string; unassigned: boolean; viewer: string };

const NO_ASSIGN: AskAssignWrite = {
  ...NOTHING_SAVED,
  discard: undefined,
  retry: undefined,
  submit: () => {},
};

function useDrawnAssign(facts: Pick<AssignFacts, "askId" | "issueKey"> | undefined): {
  held: boolean;
  write: AskAssignWrite;
} {
  const writes = useContext(AskAssignWritesContext);
  const { askId, issueKey } = facts ?? {};
  if (askId !== undefined && writes === undefined) {
    throw new Error("Assign to me is drawn outside an Inbox");
  }
  const draw = writes?.draw;
  useLayoutEffect(
    () => (askId === undefined || issueKey === undefined ? undefined : draw?.(askId, issueKey)),
    [askId, draw, issueKey]
  );
  const write = askId === undefined ? NO_ASSIGN : (writes?.of(askId) ?? NO_ASSIGN);
  const held = useHeldThroughAnswer(write.pending);
  return { held, write };
}

function assignWords(issueKey: string, pending: boolean): { label: string; name: string } {
  return pending
    ? { label: "Assigning…", name: `Assigning ${issueKey} to you…` }
    : { label: "Assign to me", name: `Assign ${issueKey} to me` };
}

export function AssignToMe({
  askId,
  issueKey,
  viewer,
}: {
  askId: string;
  issueKey: string;
  viewer: string;
}): ReactNode {
  const { held, write } = useDrawnAssign({ askId, issueKey });
  const { label, name } = assignWords(issueKey, write.pending);
  return (
    <>
      <span className="inline-flex items-center xl:any-pointer-coarse:min-h-11">
        <Button
          aria-label={name}
          {...ASSIGN_MARK}
          onClick={(event) => {
            armHeldClick(event);
            write.submit(viewer);
          }}
          pending={held}
        >
          {label}
        </Button>
      </span>
      {write.failed ? (
        <div className="basis-full">
          <QueryError
            message={write.error ?? `Could not assign ${issueKey} to you.`}
            onRetry={write.retry}
            retrying={write.pending}
          />
        </div>
      ) : null}
    </>
  );
}

export function useAssignRow(
  facts: AssignFacts | undefined,
  onSettled: (() => void) | undefined
): MoreRowProps | undefined {
  const writes = useContext(AskAssignWritesContext);
  const write = facts === undefined ? undefined : writes?.of(facts.askId);
  const pending = write?.pending ?? false;
  const held = useHeldThroughAnswer(pending);
  const pressed = useRef(false);
  useEffect(() => {
    if (pending || !pressed.current) return;
    pressed.current = false;
    onSettled?.();
  }, [onSettled, pending]);
  if (facts === undefined || write === undefined) return undefined;
  if (!facts.unassigned && !pending && !write.failed) return undefined;
  return {
    ...assignWords(facts.issueKey, pending),
    held,
    id: "assign",
    onPress: () => {
      pressed.current = true;
      write.submit(facts.viewer);
    },
    stays: true,
  };
}

export function useHeadAssign(facts: AssignFacts | undefined): {
  readonly note: CardHeaderNote | undefined;
  readonly press: CardHeaderPress | undefined;
} {
  const { held, write } = useDrawnAssign(facts);
  const note = useRefusalNote("assign", {
    ...write,
    pending: held,
    words: write.error ?? `Could not assign ${facts?.issueKey} to you.`,
  });
  if (facts === undefined || (!facts.unassigned && !write.pending && !write.failed)) {
    return { note: undefined, press: undefined };
  }
  return {
    note,
    press: {
      ...assignWords(facts.issueKey, write.pending),
      held,
      onPress: (event) => {
        armHeldClick(event);
        write.submit(facts.viewer);
      },
    },
  };
}
