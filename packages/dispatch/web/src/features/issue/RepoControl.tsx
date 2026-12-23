import {
  GITHUB_REPOSITORY_NAME_PATTERN,
  parseGitHubRepository,
} from "@legion/contracts/github-repository-names";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import { projectsQuery } from "../../api/queries";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import type { PageWords } from "../../components/tooltips";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  badgeLow,
  badgePrimary,
  focusBorder,
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
  textSecondaryHoverToPrimary,
} from "../../theme/classes";
import {
  dangerText,
  focusVisibleRing,
  inputClasses,
  pageInkText,
  pageMutedText,
  pageQuietText,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import type { EVENT_FRESH } from "../refs/reference-target";
import { NOT_OWNER_NAME } from "../settings/classes";
import { focusOnDocument } from "../shell/roving";
import {
  badgeReachHandlers,
  badgeSelectPageTrigger,
  badgeSelectPageWrapper,
  badgeSelectTruncatedBadge,
} from "./badge-select";
import { useDetailsRefusal } from "./HeaderDetails";
import { pickLook } from "./issue-field-looks";
import { useIssueRepo } from "./useIssueRepo";

const INHERIT = "";

type RepoLayoutMode = "page-details" | "page-inline" | "today";

interface RepoLayout {
  readonly box: string;
  readonly clear: string;
  readonly line: string;
  readonly place: string;
  readonly placeText: string;
}

const REPO_LAYOUTS: Readonly<Record<RepoLayoutMode, RepoLayout>> = {
  today: {
    box: "w-full min-w-0 text-ellipsis",
    clear: "absolute inset-y-0 right-0 inline-flex w-8",
    line: "w-full min-w-0 flex-wrap",
    place: "inline-flex w-full min-w-0 max-w-md",
    placeText: "inline-flex w-full min-w-0",
  },
  "page-details": {
    box: "w-full min-w-0 [&::-webkit-calendar-picker-indicator]:hidden",
    clear: "inline-flex min-h-11 min-w-11 md:min-h-7 md:min-w-8",
    line: "w-full min-w-0 max-w-full flex-wrap",
    place: "flex w-full min-w-0 max-w-full flex-wrap gap-y-1",
    placeText: "inline-flex min-w-0 max-w-full",
  },
  "page-inline": {
    box: "w-full min-w-0",
    clear: "absolute inset-y-0 right-0 inline-flex w-8",
    line: "min-w-0 max-w-full flex-wrap",
    place: "inline-flex w-[200px] min-w-0 max-w-full",
    placeText: "inline-flex min-w-0 max-w-full",
  },
};

const CLEAR_EXPLAINS = "Clear it, and the issue inherits a repository again";

const ON_PAGE = {
  box: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  clear: `${pageMutedText} hover:text-page-ink`,
  inherited: pageQuietText,
  none: `${pageQuietText} hover:text-page-muted`,
  own: pageInkText,
} as const;

export function repoControlName(issueKey: string): string {
  return `Repository of ${issueKey}`;
}

export function repoTextControlName(
  issueKey: string,
  state: {
    readonly resolvedRepo: string | null;
    readonly words: Pick<PageWords, "CONTROL_LABELS">;
  }
): string {
  return `${state.resolvedRepo ?? state.words.CONTROL_LABELS.none}, ${repoControlName(issueKey)}`;
}

export type RepoControlFailure = {
  readonly message: string;
  readonly retry: (() => void) | undefined;
  readonly stopped: boolean;
};

export function RepoControl({
  disabled = false,
  inRow = false,
  issueKey,
  project,
  projectsFreshness,
  repo,
  resolvedRepo,
  sayFailure,
}: {
  disabled?: boolean;
  /** Whether the control is the value of a row of the new issue page's Details. It acts inside
   *  `NoTooltips` alone. */
  inRow?: boolean;
  issueKey: string;
  project: string;
  /** The options of the read of the project list, in place of the app's defaults
   *  (`RepositoryBox`). It acts inside `NoTooltips` alone. */
  projectsFreshness?: typeof EVENT_FRESH;
  repo: string | null;
  resolvedRepo: string | null;
  /** Says a failed write in the host's own line, in place of `QueryError` (`RepositoryBox`). It
   *  acts inside `NoTooltips` alone. */
  sayFailure?: (failure: RepoControlFailure) => ReactNode;
}): ReactNode {
  const shared = { disabled, issueKey, project, repo, resolvedRepo };
  return useTooltips() ? (
    <RepositoryList {...shared} />
  ) : (
    <RepositoryBox
      {...shared}
      inRow={inRow}
      projectsFreshness={projectsFreshness}
      sayFailure={sayFailure}
    />
  );
}

function RepositoryList({
  disabled,
  issueKey,
  project,
  repo: hostRepo,
  resolvedRepo: hostResolvedRepo,
}: {
  disabled: boolean;
  issueKey: string;
  project: string;
  repo: string | null;
  resolvedRepo: string | null;
}): ReactNode {
  const descriptionId = useId();
  const [wanted, setWanted] = useState(false);
  const write = useIssueRepo(issueKey, hostRepo);
  useDetailsRefusal(
    write.failed && write.stopped === undefined
      ? (write.error ?? `Could not update the repository of ${issueKey}.`)
      : null
  );
  const repo = write.shown;
  const resolvedRepo =
    repo === hostRepo
      ? hostResolvedRepo
      : (pickLook({ field: "repo", issueKey, value: repo }).fields.resolved_repo ??
        hostResolvedRepo);
  const projects = useQuery({
    ...projectsQuery(),
    enabled: wanted || resolvedRepo === null,
    select: (listed) => listed.find((candidate) => candidate.key === project)?.default_repo,
  });
  const defaultRepo = projects.data;
  const [open, setOpen] = useState(false);
  const [refused, setRefused] = useState(false);
  const failure = projects.isError ? "Could not load projects." : null;
  const options = [
    ...(defaultRepo === undefined ? [] : [defaultRepo]),
    ...(repo === null || repo === defaultRepo ? [] : [repo]),
  ];
  const value = repo ?? INHERIT;
  const tone = repo === null ? badgeLow : badgePrimary;
  const shown = resolvedRepo ?? "No repository";
  const description =
    resolvedRepo !== null && repo === null ? `${shown}, inherited or the project's default` : shown;
  const title =
    repo !== null ? repo : resolvedRepo !== null ? "Inherited or the project's default" : "";
  const give = (typed: string): boolean => {
    if (parseGitHubRepository(typed) === undefined) {
      setRefused(true);
      return false;
    }
    write.submit(typed);
    return true;
  };
  return (
    <div
      className={`flex ${REPO_LAYOUTS.today.line} items-center gap-2 text-sm ${textSecondaryOnSurface}`}
    >
      <span
        className={`${badgeSelectPageWrapper} ${disabled ? "opacity-50" : ""}`}
        {...badgeReachHandlers(() => setWanted(true))}
      >
        <MultiSelect
          createLabel={(typed) => `Use "${typed}"`}
          disabled={disabled}
          emptyMessage={
            projects.isPending ? "Loading repositories…" : "No repository matches that."
          }
          error={refused ? NOT_OWNER_NAME : failure}
          label={repoControlName(issueKey)}
          mode="single"
          onCreate={give}
          onOpenChange={(next) => {
            setOpen(next);
            setRefused(false);
          }}
          onPick={(picked) => {
            if (picked !== value) write.submit(picked === INHERIT ? null : picked);
          }}
          onQueryChange={() => setRefused(false)}
          open={open}
          optionLabel={(candidate) => (candidate === INHERIT ? "Inherit" : candidate)}
          options={[INHERIT, ...options]}
          searchInvalid={refused}
          searchLabel="Search repositories"
          searchPlaceholder="owner/name"
          triggerClassName={badgeSelectPageTrigger}
          triggerDescribedBy={descriptionId}
          triggerTitle={title}
          value={value}
        >
          <span
            className={`${badgeSelectTruncatedBadge} font-mono ${tone.bg} ${tone.text}`}
            title={resolvedRepo === null ? undefined : description}
          >
            {shown}
          </span>
        </MultiSelect>
        <span className="sr-only" id={descriptionId}>
          {description}
        </span>
      </span>
      {failure === null ? null : (
        <QueryError
          message={failure}
          onRetry={() => void projects.refetch()}
          retrying={projects.isFetching}
        />
      )}
      {write.failed ? (
        <QueryError
          message={write.error ?? `Could not update the repository of ${issueKey}.`}
          onRetry={write.retry}
          retrying={write.pending}
        />
      ) : null}
    </div>
  );
}

function RepositoryBox({
  disabled = false,
  inRow = false,
  issueKey,
  project,
  projectsFreshness,
  repo: hostRepo,
  resolvedRepo: hostResolvedRepo,
  sayFailure,
}: {
  disabled?: boolean;
  /** Whether the control is the value of a row of the new issue page's Details. It acts inside
   *  `NoTooltips` alone. */
  inRow?: boolean;
  issueKey: string;
  project: string;
  /** The options of the read of the project list the suggestion comes from (`projectsQuery`), in
   *  place of the app's defaults. A host whose reads events keep fresh passes their options,
   *  since a project's event reads the list again (`api/event-refresh.ts`), and a window focus
   *  30 s after the read, the app's staleness, would read it again for nothing. Without it the
   *  read keeps the app's defaults. The host passes the options rather than this file importing
   *  them because the new page's browser tests load this file in Node
   *  (`e2e/issue-page-h.e2e.ts`), and `EVENT_FRESH`'s module reaches the document schema's JSON
   *  (`refs/markdown-engine.ts`, `doc/schema.ts`), which stops that test file from loading. Only
   *  its type is imported, which the build removes. */
  projectsFreshness?: typeof EVENT_FRESH;
  repo: string | null;
  resolvedRepo: string | null;
  /** Says a failed write in the host's own line, in place of `QueryError`, while it stands
   *  refused. The host draws the line, so the control imports nothing of the new issue page that
   *  passes it, and the page's word list loads with that page alone (`components/tooltips.tsx`). */
  sayFailure?: (failure: RepoControlFailure) => ReactNode;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const inDetails = page !== null && inRow;
  const [draft, setDraft] = useState<string | null>(null);
  const [refused, setRefused] = useState(false);
  const [opened, setOpened] = useState(false);
  const write = useIssueRepo(issueKey, hostRepo);
  const refusal = refused
    ? NOT_OWNER_NAME
    : write.failed && write.stopped === undefined
      ? (write.error ?? `Could not update the repository of ${issueKey}.`)
      : null;
  useDetailsRefusal(refusal);
  const repo = write.shown;
  const resolvedRepo =
    repo === hostRepo
      ? hostResolvedRepo
      : (pickLook({ field: "repo", issueKey, value: repo }).fields.resolved_repo ??
        hostResolvedRepo);
  const defaultRepo = useQuery({
    ...projectsQuery(),
    ...projectsFreshness,
    select: (projects) => projects.find((candidate) => candidate.key === project)?.default_repo,
  }).data;
  const descriptionId = useId();
  const suggestionsId = useId();
  const clearDescriptionId = `${descriptionId}clear`;
  const description =
    resolvedRepo === null
      ? "No repository"
      : repo === null
        ? `${resolvedRepo}, inherited or the project's default`
        : resolvedRepo;
  const shownDescription =
    page === null ? (
      description
    ) : resolvedRepo === null ? (
      page.CONTROL_LABELS.no_repository
    ) : (
      <>
        <span {...page.authorText}>{resolvedRepo}</span>
        {repo === null ? `, ${page.CONTROL_LABELS.repository_inherited}` : null}
      </>
    );
  const lineText = page === null ? textSecondaryOnSurface : inDetails ? pageInkText : pageMutedText;
  const restore = () => {
    setDraft(null);
    setRefused(false);
  };
  const commit = () => {
    if (draft === null) {
      return;
    }
    const typed = draft.trim();
    if (typed !== "" && parseGitHubRepository(typed) === undefined) {
      setRefused(true);
      return;
    }
    restore();
    if (typed !== (repo ?? "")) {
      write.submit(typed === "" ? null : typed);
      setOpened(false);
    }
  };
  const showsText = inDetails && !opened && draft === null && !write.pending;
  const showsNone = showsText && resolvedRepo === null;
  const noneControl = useRef<HTMLButtonElement>(null);
  const textControl = useRef<HTMLButtonElement>(null);
  const box = useRef<HTMLInputElement>(null);
  /** The place the row's text or the box is drawn in, the box's clear control with it. */
  const place = useRef<HTMLSpanElement>(null);
  // Whether the focus is on the row's text or in the box, its clear control included. Whichever
  // of them takes the other's place takes the focus the other held, which the one leaving the
  // page drops to the document: a press of the text leaves it in the box; Escape, or a write that
  // lands, on the text, which then says what the issue resolves to. "None" and the repository's
  // text, drawn in each other's place as the issue's repository changes under them, hand nothing
  // on, since that change is no press of the reader's: where the row drew text in its last commit
  // (`wasText`) and draws text again, the focus the one leaving held stays on the page's body, as
  // for every change the reader did not make, and the row no longer counts it as held. Between
  // the text and the box, only a focus still on the document is taken (`focusOnDocument`):
  // anywhere else, the reader put it there.
  const focusHeld = useRef(false);
  const wasText = useRef(showsText);
  useEffect(() => {
    const drewText = wasText.current;
    wasText.current = showsText;
    if (drewText && showsText) {
      focusHeld.current = false;
      return;
    }
    if (!focusHeld.current || !focusOnDocument()) return;
    (showsNone ? noneControl : showsText ? textControl : box).current?.focus();
  }, [showsNone, showsText]);
  const opensBox = {
    onBlur: () => {
      focusHeld.current = false;
    },
    onClick: () => {
      focusHeld.current = true;
      setOpened(true);
    },
    onFocus: () => {
      focusHeld.current = true;
    },
  };
  const layout = REPO_LAYOUTS[page === null ? "today" : inDetails ? "page-details" : "page-inline"];
  const placeLayout = page !== null && showsText ? layout.placeText : layout.place;
  return (
    <div className={`flex ${layout.line} items-center gap-2 text-sm ${lineText}`}>
      {page === null || inDetails ? null : (
        <span className="font-medium" {...page.pageChrome}>
          {`${page.PROPERTY_LABELS.repository}:`}
        </span>
      )}
      {showsNone ? (
        <button
          aria-label={repoTextControlName(issueKey, { resolvedRepo, words: page })}
          className={`min-h-11 rounded-sm outline-none focus-visible:ring-2 disabled:opacity-50 md:min-h-7 ${ON_PAGE.none} ${focusVisibleRing}`}
          disabled={disabled}
          ref={noneControl}
          type="button"
          {...opensBox}
          {...page.pageChrome}
        >
          {page.CONTROL_LABELS.none}
        </button>
      ) : (
        // biome-ignore lint/a11y/noStaticElementInteractions: the place takes no key of its own; it only hears an Escape the box or its clear control inside it sends up, so it needs no role.
        <span
          className={`relative ${placeLayout} items-center`}
          onKeyDown={
            page === null || showsText
              ? undefined
              : (event) => {
                  if (event.key !== "Escape" || inputMethodKey(event)) return;
                  event.preventDefault();
                  event.stopPropagation();
                  restore();
                  setOpened(false);
                }
          }
          ref={place}
        >
          {showsText && resolvedRepo !== null ? (
            <button
              aria-describedby={descriptionId}
              aria-label={repoTextControlName(issueKey, { resolvedRepo, words: page })}
              className={`min-h-11 min-w-0 max-w-full rounded-sm text-left font-mono text-xs [overflow-wrap:anywhere] outline-none focus-visible:ring-2 disabled:opacity-50 md:min-h-7 ${repo === null ? ON_PAGE.inherited : ON_PAGE.own} ${focusVisibleRing}`}
              disabled={disabled}
              ref={textControl}
              type="button"
              {...opensBox}
              {...page.authorText}
            >
              {resolvedRepo}
            </button>
          ) : (
            <>
              <input
                aria-describedby={descriptionId}
                aria-invalid={refused || undefined}
                aria-label={repoControlName(issueKey)}
                autoComplete="off"
                className={`min-h-11 ${layout.box} rounded-sm border py-0.5 pl-1.5 font-mono text-xs outline-none focus-visible:ring-2 disabled:opacity-50 md:min-h-7 ${repo === null || inDetails ? "pr-1.5" : "pr-8"} ${page === null ? inputClasses(false) : ON_PAGE.box} ${focusVisibleRing}`}
                disabled={disabled}
                list={suggestionsId}
                onBlur={(event) => {
                  if (
                    page === null ||
                    (document.hasFocus() && place.current?.contains(event.relatedTarget) !== true)
                  ) {
                    focusHeld.current = false;
                    setOpened(false);
                  }
                  commit();
                }}
                onChange={(event) => {
                  setDraft(event.target.value);
                  setRefused(false);
                }}
                onFocus={() => {
                  focusHeld.current = true;
                }}
                onKeyDown={(event) => {
                  if (inputMethodKey(event)) return;
                  if (event.key === "Enter") {
                    event.preventDefault();
                    commit();
                  } else if (event.key === "Escape" && page === null) {
                    restore();
                  }
                }}
                onMouseDown={(event) => event.stopPropagation()}
                onPointerDown={(event) => event.stopPropagation()}
                onTouchStart={(event) => event.stopPropagation()}
                pattern={GITHUB_REPOSITORY_NAME_PATTERN}
                placeholder={resolvedRepo ?? "owner/name"}
                ref={box}
                spellCheck={false}
                value={draft ?? repo ?? ""}
              />
              {repo === null ? null : (
                <button
                  aria-describedby={page === null ? undefined : clearDescriptionId}
                  aria-label={`Clear the repository of ${issueKey}`}
                  className={`${layout.clear} items-center justify-center rounded-sm text-base outline-none focus-visible:ring-2 disabled:opacity-50 ${page === null ? textSecondaryHoverToPrimary : ON_PAGE.clear} ${focusVisibleRing}`}
                  disabled={disabled}
                  onBlur={
                    page === null
                      ? undefined
                      : (event) => {
                          if (
                            document.hasFocus() &&
                            place.current?.contains(event.relatedTarget) !== true
                          ) {
                            focusHeld.current = false;
                            setOpened(false);
                          }
                        }
                  }
                  onClick={() => {
                    // A keyboard press moves into the box before the optimistic clear removes
                    // this button. A pointer press leaves focus in the box (`onMouseDown`).
                    box.current?.focus();
                    restore();
                    write.submit(null);
                    setOpened(false);
                  }}
                  onFocus={
                    page === null
                      ? undefined
                      : () => {
                          focusHeld.current = true;
                        }
                  }
                  // A press here must not take focus from the box. The box writes what was typed
                  // when it is left, so the press would write a repository the reader is throwing
                  // away and the click after it would write the clear: two writes for one action.
                  onMouseDown={(event) => event.preventDefault()}
                  title={tooltips ? CLEAR_EXPLAINS : undefined}
                  type="button"
                >
                  <span aria-hidden="true">×</span>
                </button>
              )}
              <datalist id={suggestionsId}>
                {defaultRepo === undefined ? null : <option value={defaultRepo} />}
              </datalist>
            </>
          )}
          {}
          <span className="sr-only" id={descriptionId} {...page?.pageChrome}>
            {shownDescription}
          </span>
          {page === null || repo === null || showsText ? null : (
            <span className="sr-only" id={clearDescriptionId} {...page.pageChrome}>
              {CLEAR_EXPLAINS}
            </span>
          )}
        </span>
      )}
      {}
      {page === null || resolvedRepo === null || repo !== null ? null : (
        <span aria-hidden="true" className="text-xs" {...page.pageChrome}>
          {page.CONTROL_LABELS.repository_inherited}
        </span>
      )}
      {refused ? (
        <p
          className={page === null ? dangerText : pageFailedText}
          role="alert"
          {...page?.pageChrome}
        >
          {NOT_OWNER_NAME}
        </p>
      ) : null}
      {sayFailure === undefined && write.failed ? (
        <QueryError
          message={write.error ?? `Could not update the repository of ${issueKey}.`}
          onRetry={write.retry}
          retrying={write.pending}
        />
      ) : null}
      {write.failed && sayFailure !== undefined
        ? sayFailure({
            message: write.error ?? `Could not update the repository of ${issueKey}.`,
            retry: write.retry,
            stopped: write.stopped !== undefined,
          })
        : null}
    </div>
  );
}
