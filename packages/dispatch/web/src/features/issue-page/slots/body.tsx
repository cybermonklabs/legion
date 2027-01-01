import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link, Navigate, useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { useLeavingWatch } from "../../../hooks/useFocusHandOff";
import {
  primaryButtonBg,
  primaryButtonHoverBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../../theme/shell-classes";
import { ItemMatchList } from "../../issue/ItemMatchList";
import type { ItemLanding, ItemRoute } from "../../issue/useItemLanding";
import { focusIsLoose } from "../../shell/roving";
import {
  type AddressFallback,
  landingPath,
  namedBy,
  outlineItemRoute,
  useAddressFallback,
  useAddressTarget,
} from "../address-target";
import { useCurrentPoint } from "../current-point";
import { IssuePresetPanels, useOutlineEditing } from "../IssuePresetPanels";
import { IssueTree } from "../IssueTree";
import { issueAddress, presetPath } from "../issue-address";
import { artifactsBySlug } from "../issue-artifacts";
import { NoTooltips } from "../NoTooltips";
import { useOutlineReads } from "../outline-reads";
import { useOutlineRequest } from "../outline-request";
import { KEY_REPORTS } from "../page-structure";
import { ADDRESS_FALLBACK_WORDS, EMPTY_STATE_LINES } from "../page-words";
import { presetView } from "../presets";
import { ContinuedRedirect, useFollowingReaderActs } from "../reader-acts";
import type { SlotProps } from "../slot-props";
import { specSummary } from "../spec-summary";
import { KeepTextMargin, TextMarginThread } from "../TextMargin";
import { type AddressedTextThread, useAddressedTextThread } from "../text-comment-landing";
import { FailedLineLeaves, FailedReadLine, useRetryFocus } from "./failed-read-line";
import { useFollowing } from "./following";

export function BodySlot({
  issue,
  retryActs,
  route,
}: SlotProps & {
  readonly retryActs?: RefObject<AbortController | undefined>;
}): ReactNode {
  const { hash, search } = useLocation();
  const following = useFollowing();
  const specSlug = primarySpec(issue)?.slug;
  const address = issueAddress(route, search, hash, specSlug);
  const { failed, namesHeld, published, reads, readsHeld, readsSettled, root } =
    useOutlineReads(issue);
  const key = issue.key;
  const point = useCurrentPoint(root);
  const addressed = useAddressTarget(root, address);
  const memo = useMemo(() => specSummary(root, specSlug ?? "")?.id, [root, specSlug]);
  const [keptLanding, keepTextMargin] = useState<AddressedTextThread>();
  const { landing, pending, unavailable } = useAddressedTextThread(
    outlineItemRoute(route, search, address),
    issue,
    reads.comments,
    readsSettled,
    root,
    memo,
    keptLanding
  );
  const fallback = useAddressFallback({
    address,
    issue,
    reads,
    readsHeld: readsHeld && !pending && unavailable === undefined,
    reveal: landing?.reveal ?? addressed.reveal,
    root,
    route,
    search,
    treeRetry: retryActs?.current,
  });
  const ancestor = fallback?.kind === "agents-only" ? fallback.ancestor : undefined;
  const reveal = landing?.reveal ?? ancestor;
  const named = useMemo(
    () => (reveal === undefined ? addressed.named : namedBy(reveal)),
    [addressed.named, reveal]
  );
  const view = useMemo(
    () => presetView(root, "conversation", address.filter, named, memo),
    [address.filter, memo, named, root]
  );
  const artifacts = useMemo(() => artifactsBySlug(issue), [issue]);
  const request = useOutlineRequest();
  const followingActs = useFollowingReaderActs();
  const [positionActs, armPositionRetry] = useRetryFocus(following);
  const acts = retryActs?.current === undefined ? followingActs : retryActs;
  const addressActs = positionActs ?? acts;
  const box = useRef<HTMLDivElement>(null);
  const retried = useLeavingWatch();
  const retry = useCallback(
    (again: () => void) => {
      retried.start(true, (node) => box.current?.contains(node) === true);
      again();
    },
    [retried]
  );
  const retryPosition = (again: () => void) => {
    armPositionRetry();
    retry(again);
  };
  const retrying = unavailable?.retrying ?? (fallback?.kind === "landing" && fallback.retrying);
  useEffect(() => {
    if (!retrying) retried.take();
  }, [retried, retrying]);
  const takesFocus = useCallback(
    (drawn: HTMLElement, signal: AbortSignal | undefined) => {
      if (signal?.aborted !== true) return true;
      if (retried.held() === undefined || !focusIsLoose(drawn)) return false;
      retried.take();
      return true;
    },
    [retried]
  );
  const { onEditing, panels } = useOutlineEditing(issue);
  const isClosed = issue.closed_at !== null;
  const body = (
    <NoTooltips>
      {}
      <div
        className="mx-auto flex w-full max-w-[1000px] min-w-0 flex-col max-[761px]:-mr-1 max-[761px]:-ml-2 max-[761px]:w-auto"
        data-issue-body=""
        ref={box}
      >
        {unavailable !== undefined ? (
          <FailedLineLeaves value={undefined}>
            <ItemReadFailed
              {...ADDRESS_FALLBACK_WORDS.items.comment.unreadable}
              acts={undefined}
              failure={unavailable.failure}
              key={following}
              onRetry={() => retryPosition(unavailable.retry)}
              retrying={unavailable.retrying}
              takesFocus={keepOutlineFocus}
            />
          </FailedLineLeaves>
        ) : null}
        {fallback?.kind === "landing" ? (
          <ItemFallback
            acts={acts}
            fallback={fallback}
            key={following}
            retry={retry}
            takesFocus={takesFocus}
          />
        ) : fallback?.kind === "absent" ? (
          <NotFoundLine
            {...ADDRESS_FALLBACK_WORDS[fallback.target.kind]}
            acts={acts}
            issueKey={key}
            key={following}
            takesFocus={takesFocus}
          />
        ) : (
          <IssueTree
            addressActs={addressActs}
            addressKey={following}
            artifacts={artifacts}
            context={view.context}
            emptyLine={
              address.filter === ""
                ? EMPTY_STATE_LINES.conversation
                : namesHeld
                  ? EMPTY_STATE_LINES.no_match
                  : undefined
            }
            failedReads={failed}
            filtering={view.filtering}
            focusReveal={!pending}
            keepAddressedMargin={keptLanding !== undefined && landing !== undefined}
            holdsEscape={address.filter !== ""}
            isClosed={isClosed}
            {...(ancestor === undefined ? {} : { landingReport: KEY_REPORTS.agents_thread })}
            onEditing={onEditing}
            point={point}
            published={published}
            readsHeld={readsHeld}
            readsSettled={readsSettled && !pending}
            {...(request === undefined ? {} : { request })}
            reveal={pending ? undefined : (reveal ?? addressed.reveal)}
            root={view.root}
            rootRow={view.rootRow}
          />
        )}
      </div>
      <IssuePresetPanels {...panels} />
    </NoTooltips>
  );
  return (
    <KeepTextMargin value={keepTextMargin}>
      <TextMarginThread value={landing}>{body}</TextMarginThread>
    </KeepTextMargin>
  );
}

const keepOutlineFocus = () => false;

function ItemFallback({
  acts,
  fallback,
  retry,
  takesFocus,
}: {
  acts: ReaderActs;
  fallback: Extract<AddressFallback, { kind: "landing" }>;
  retry: (again: () => void) => void;
  takesFocus: TakesFocus;
}): ReactNode {
  const { failure, landing, retrying, route } = fallback;
  if (landing.kind === "redirect" && landing.owner !== undefined) {
    return <ContinuedRedirect to={landingPath(landing.to)} />;
  }
  if (landing.kind === "redirect" || landing.kind === "rewrite") {
    return <Navigate replace to={landingPath(landing.to)} />;
  }
  if (landing.kind === "ambiguous") {
    return (
      <MatchList
        acts={acts}
        candidates={landing.candidates}
        route={route}
        takesFocus={takesFocus}
      />
    );
  }
  const words = ADDRESS_FALLBACK_WORDS.items[route.kind];
  if (landing.kind === "missing") {
    return (
      <NotFoundLine {...words.missing} acts={acts} issueKey={route.key} takesFocus={takesFocus} />
    );
  }
  return (
    <ItemReadFailed
      {...words.unreadable}
      acts={acts}
      failure={failure}
      onRetry={() => retry(landing.retry)}
      retrying={retrying}
      takesFocus={takesFocus}
    />
  );
}

function MatchList({
  acts,
  candidates,
  route,
  takesFocus,
}: {
  acts: ReaderActs;
  candidates: Extract<ItemLanding, { kind: "ambiguous" }>["candidates"];
  route: ItemRoute;
  takesFocus: TakesFocus;
}): ReactNode {
  const list = useFocusOnDraw<HTMLDivElement>(takesFocus, acts);
  return (
    <div ref={list} tabIndex={-1}>
      <ItemMatchList candidates={candidates} route={route} />
    </div>
  );
}

type TakesFocus = (drawn: HTMLElement, signal: AbortSignal | undefined) => boolean;
type ReaderActs = RefObject<AbortController | undefined> | undefined;

function useFocusOnDraw<T extends HTMLElement>(takesFocus: TakesFocus, acts: ReaderActs) {
  const element = useRef<T>(null);
  useEffect(() => {
    const drawn = element.current;
    if (drawn !== null && takesFocus(drawn, acts?.current?.signal)) drawn.focus();
  }, [acts, takesFocus]);
  return element;
}

function NotFoundLine({
  acts,
  heading,
  issueKey,
  line,
  takesFocus,
}: {
  acts: ReaderActs;
  heading: string;
  issueKey: string;
  line: { readonly after: string; readonly before: string };
  takesFocus: TakesFocus;
}): ReactNode {
  const title = useFocusOnDraw<HTMLHeadingElement>(takesFocus, acts);
  return (
    <section>
      <h2 className="mb-2 text-xl font-semibold" ref={title} tabIndex={-1}>
        {heading}
      </h2>
      <p className={textSecondaryOnCanvas}>{`${line.before}${issueKey}${line.after}`}</p>
      <Link
        className={`mt-4 inline-block rounded-lg px-3 py-2 text-sm font-medium ${primaryButtonBg} ${primaryButtonHoverBg}`}
        to={presetPath(issueKey, "conversation")}
      >
        {`${ADDRESS_FALLBACK_WORDS.back.before}${issueKey}${ADDRESS_FALLBACK_WORDS.back.after}`}
      </Link>
    </section>
  );
}

function ItemReadFailed({
  acts,
  failure,
  heading,
  message,
  onRetry,
  retrying,
  takesFocus,
}: {
  acts: ReaderActs;
  failure: number;
  heading: string;
  message: string;
  onRetry: () => void;
  retrying: boolean;
  takesFocus: TakesFocus;
}): ReactNode {
  const title = useFocusOnDraw<HTMLHeadingElement>(takesFocus, acts);
  return (
    <section>
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} ref={title} tabIndex={-1}>
        {heading}
      </h2>
      <div className="mt-2">
        <FailedReadLine failure={failure} message={message} onRetry={onRetry} retrying={retrying} />
      </div>
    </section>
  );
}
