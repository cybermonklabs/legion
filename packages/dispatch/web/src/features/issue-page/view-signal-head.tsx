import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useLayoutEffect,
  useMemo,
  useState,
} from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../api/issue-cache";
import type { IssueDetails } from "../../api/types";
import { pageDecisionText, pageFailedText } from "../../theme/classes";
import { pageQuietText } from "../../theme/shell-classes";
import type { IssueRoute } from "../refs/page-routes";
import { issueAddress } from "./issue-address";
import { useOutlineReads } from "./outline-reads";
import { authorText, pageChrome } from "./page-structure";
import { FILTER_SIGNAL_WORDS, type Preset } from "./page-words";
import { type Filter, filterSignals, isFilter, type PresetSignal } from "./presets";
import { useWaitingCount } from "./threads/ThreadList";
import { useWhoIsReading } from "./useIssueTree";

/**
 * The signals the view row and an open view's own header share: the four filters' signals from
 * the issue's tree (undefined until every read they depend on has answered), and Threads' signal
 * from the reader's unread threads (undefined at 0 or while that read has not answered).
 */
export interface ViewSignals {
  readonly signals: Readonly<Record<Filter, PresetSignal>> | undefined;
  readonly threads: PresetSignal | undefined;
}

const EMPTY_SIGNALS: ViewSignals = { signals: undefined, threads: undefined };

const ViewSignalsContext = createContext<ViewSignals>(EMPTY_SIGNALS);

const PublishViewSignalsContext = createContext<(next: ViewSignals) => void>(() => {});

/** The views that draw a signal header above their own content when their signal holds words. */
const SIGNAL_HEAD_PRESETS: Readonly<Partial<Record<Preset, true>>> = {
  decisions: true,
  plan: true,
  threads: true,
  verification: true,
};

/** The Threads signal: its count and unit word, or undefined at 0 or while its read is out. */
export function threadsSignal(count: number | undefined): PresetSignal | undefined {
  return count === undefined || count === 0 ? undefined : { count, unit: "new_replies" };
}

/**
 * Reads the issue's view signals once for both the view row and the open view's header: the four
 * filter signals follow `?q=` and stay undefined until the tree's reads, the reader's login and,
 * under `?q=`, the names hold; the Threads signal reads the reader's unread threads over the
 * shared query key.
 */
export function useViewSignals(issue: IssueDetails, route: IssueRoute): ViewSignals {
  const { hash, search } = useLocation();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const { namesHeld, readsHeld, root } = useOutlineReads(issue);
  // Decisions' flag counts the decisions marked `waiting` for the reader.
  const viewer = useWhoIsReading().data?.login;
  // The four filter signals follow `?q=` and stay hidden until their reads are ready.
  const signals = useMemo(
    () =>
      readsHeld && viewer !== undefined && (namesHeld || address.filter === "")
        ? filterSignals(root, address.filter)
        : undefined,
    [address.filter, namesHeld, readsHeld, root, viewer]
  );
  // The Threads count, by Threads' own rule over the reader's unread threads.
  const waiting = useWaitingCount(issue.key, issue.project);
  const threads = useMemo(() => threadsSignal(waiting), [waiting]);
  return useMemo(() => ({ signals, threads }), [signals, threads]);
}

function sameSignals(a: ViewSignals, b: ViewSignals): boolean {
  return (
    a.signals === b.signals &&
    a.threads?.count === b.threads?.count &&
    a.threads?.unit === b.threads?.unit
  );
}

/**
 * Holds the view signals published by the view row so the open view's header reads the same
 * source without sending a second read. Mounted in `slots/providers.tsx` per issue; a unit test
 * may supply `value` directly.
 */
export function ViewSignalsProvider({
  children,
  value,
}: {
  readonly children: ReactNode;
  readonly value?: ViewSignals;
}): ReactNode {
  const [held, setHeld] = useState<ViewSignals>(EMPTY_SIGNALS);
  const publish = useCallback((next: ViewSignals) => {
    setHeld((was) => (sameSignals(was, next) ? was : next));
  }, []);
  return (
    <PublishViewSignalsContext.Provider value={publish}>
      <ViewSignalsContext.Provider value={value ?? held}>{children}</ViewSignalsContext.Provider>
    </PublishViewSignalsContext.Provider>
  );
}

/** Publishes `signals` from the view row into the nearest `ViewSignalsProvider`. */
export function usePublishViewSignals(signals: ViewSignals): void {
  const publish = useContext(PublishViewSignalsContext);
  useLayoutEffect(() => {
    publish(signals);
  }, [publish, signals]);
}

/**
 * The open view's signal header, drawn first inside the view's own box above its content for
 * Verification, Plan, Decisions and Threads whenever the signal carries words beside its count:
 * Verification's failing count in the failed red, Decisions' review count in the decision violet,
 * Plan's steps and Threads' new-replies line in 12 px quiet text. Draws nothing for Dashboard,
 * Conversation, Documents, Spec, or when the signal holds no such words.
 */
export function ViewSignalHead({
  preset,
  signal,
}: {
  readonly preset: Preset;
  readonly signal?: PresetSignal;
}): ReactNode {
  const published = useContext(ViewSignalsContext);
  if (SIGNAL_HEAD_PRESETS[preset] !== true) return null;
  const resolved =
    signal ??
    (preset === "threads"
      ? published.threads
      : isFilter(preset)
        ? published.signals?.[preset]
        : undefined);
  if (resolved === undefined) return null;
  const hasUnit = resolved.unit !== undefined;
  const hasFlag = resolved.flag !== undefined;
  if (!hasUnit && !hasFlag) return null;
  return (
    <div
      className={`mb-2 text-xs leading-4 font-medium ${pageQuietText}`}
      data-view-signal-head={preset}
    >
      {resolved.unit === undefined ? null : (
        <span>
          <span {...authorText}>{resolved.count}</span>{" "}
          <span {...pageChrome}>{FILTER_SIGNAL_WORDS[resolved.unit]}</span>
        </span>
      )}
      {resolved.flag === undefined ? null : (
        <span
          className={resolved.flag.word === "failing" ? pageFailedText : pageDecisionText}
          data-preset-flag={resolved.flag.word}
          {...pageChrome}
        >
          {hasUnit ? " · " : null}
          <span {...authorText}>{resolved.flag.count}</span>{" "}
          {FILTER_SIGNAL_WORDS[resolved.flag.word]}
        </span>
      )}
    </div>
  );
}
