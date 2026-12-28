import {
  GITHUB_REPOSITORY_NAME_PATTERN,
  parseGitHubRepository,
} from "@legion/contracts/github-repository-names";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import { projectsQuery } from "../../api/queries";
import type { Project } from "../../api/types";
import { dsGhostControlStart } from "../../components/design-controls";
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
import { badgeReachHandlers } from "./badge-select";
import { useSidebarRefusal } from "./IssueSidebar";
import { pickLook } from "./issue-field-looks";
import { SHARED_CONTROL_LABELS } from "./shared-page-words";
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
  /* Chromium keeps the datalist indicator's width in the room an input gives its text even where
     the indicator is not drawn. */
  "page-details": {
    box: "w-full min-w-0 [&::-webkit-calendar-picker-indicator]:hidden [&::-webkit-calendar-picker-indicator]:w-0",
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
  return `${state.resolvedRepo ?? state.words.CONTROL_LABELS.no_repository}, ${repoControlName(issueKey)}`;
}

export type RepoControlFailure = {
  readonly message: string;
  readonly retry: (() => void) | undefined;
  readonly stopped: boolean;
};

function repositoryOrigin(
  resolvedRepo: string,
  parentKey: string | undefined,
  project: Project | undefined
): string | undefined {
  if (parentKey === undefined) return SHARED_CONTROL_LABELS.repository_inherited;
  if (project === undefined) return undefined;
  return resolvedRepo === project.default_repo
    ? SHARED_CONTROL_LABELS.repository_inherited
    : `${SHARED_CONTROL_LABELS.repository_from} ${parentKey}`;
}

export function RepoControl({
  disabled = false,
  inRow = false,
  issueKey,
  parentKey,
  project,
  projectsFreshness,
  repo,
  resolvedRepo,
  sayFailure,
}: {
  disabled?: boolean;
  inRow?: boolean;
  issueKey: string;
  /** The key of the issue above it, where it has one: the issue an inherited repository comes
   *  from when it is not the project's default (the design's 11.2, Code). Without it the line
   *  says the project gives it. Today's sidebar reads it; the new page's box does not. */
  parentKey?: string;
  project: string;
  projectsFreshness?: typeof EVENT_FRESH;
  repo: string | null;
  resolvedRepo: string | null;
  sayFailure?: (failure: RepoControlFailure) => ReactNode;
}): ReactNode {
  const shared = { disabled, issueKey, project, repo, resolvedRepo };
  return useTooltips() ? (
    <RepositoryList {...shared} parentKey={parentKey} />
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
  parentKey,
  project,
  repo: hostRepo,
  resolvedRepo: hostResolvedRepo,
}: {
  disabled: boolean;
  issueKey: string;
  parentKey: string | undefined;
  project: string;
  repo: string | null;
  resolvedRepo: string | null;
}): ReactNode {
  const descriptionId = useId();
  const [wanted, setWanted] = useState(false);
  const write = useIssueRepo(issueKey, hostRepo);
  useSidebarRefusal(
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
  // The list reads the project's default once the reader reaches for it, and at once where the
  // issue resolves to none, or inherits one that may come from an issue above it: whether the
  // inherited repository is the project's default decides the words that say where it comes from.
  const projects = useQuery({
    ...projectsQuery(),
    enabled: wanted || resolvedRepo === null || (repo === null && parentKey !== undefined),
    select: (listed) => listed.find((candidate) => candidate.key === project),
  });
  const defaultRepo = projects.data?.default_repo;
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
  const inheritedFrom =
    repo === null && resolvedRepo !== null
      ? repositoryOrigin(resolvedRepo, parentKey, projects.data)
      : undefined;
  const description = inheritedFrom === undefined ? shown : `${shown}, ${inheritedFrom}`;
  const title = repo ?? inheritedFrom ?? "";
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
      {/* The control is a design control of the one control height (28 px with a mouse, 36 px
          with a finger, with its 44 px press square), its words on the value's column and its
          name ended in an ellipsis where it runs past the row (the design's Part 5, 21.2 rules
          1 and 3). */}
      <span
        className={`inline-flex min-w-0 max-w-full ${disabled ? "opacity-50" : ""}`}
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
          triggerClassName={`${dsGhostControlStart} min-w-0 max-w-full`}
          triggerDescribedBy={descriptionId}
          triggerTitle={title}
          value={value}
        >
          <span
            className={`block min-w-0 font-mono ${resolvedRepo === null ? "whitespace-normal" : "truncate"} ${tone.text}`}
            title={resolvedRepo === null ? undefined : description}
          >
            {shown}
          </span>
        </MultiSelect>
        <span className="sr-only" id={descriptionId}>
          {description}
        </span>
      </span>
      {/* Where the repository shown comes from when it is not the issue's own, in words beside
          the badge, as the design writes them (11.2, Code; step 9's review, fix 29). Hidden
          from assistive technology because the trigger's description says the same thing. */}
      {inheritedFrom === undefined ? null : (
        <span
          aria-hidden="true"
          className={`text-xs ${textSecondaryOnSurface}`}
          data-repo-inherited=""
        >
          {inheritedFrom}
        </span>
      )}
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
  inRow?: boolean;
  issueKey: string;
  project: string;
  projectsFreshness?: typeof EVENT_FRESH;
  repo: string | null;
  resolvedRepo: string | null;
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
  useSidebarRefusal(refusal);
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
  const place = useRef<HTMLSpanElement>(null);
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
          {page.CONTROL_LABELS.no_repository}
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
