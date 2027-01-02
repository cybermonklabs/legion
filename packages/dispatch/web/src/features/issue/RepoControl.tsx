import {
  GITHUB_REPOSITORY_NAME_PATTERN,
  parseGitHubRepository,
} from "@legion/contracts/github-repository-names";
import { CONTROL_GAP, IconButton, PaletteScope, PickerFace } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import { projectsQuery } from "../../api/queries";
import { refusedFor } from "../../components/held-press";
import { CONTROL_NAME_ATTRIBUTE, MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import type { PageWords } from "../../components/tooltips";
import { usePageWords } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { focusOnDocument } from "../../lib/roving";
import { badgeLow, badgePrimary, pageFailedText } from "../../theme/classes";
import { NOT_OWNER_NAME } from "../../theme/settings-classes";
import { pageInkText, pageMutedText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { PageField } from "../issue-page/PageField";
import type { EVENT_FRESH } from "../refs/reference-queries";
import { badgeReachHandlers, badgeSelectCutBadge, badgeSelectPageWrapper } from "./badge-select";
import { useDetailsRefusal } from "./HeaderDetails";
import { pickLook } from "./issue-field-looks";
import { useIssueRepo } from "./useIssueRepo";
import { ValueTextControl } from "./ValueTextControl";

const INHERIT = "";

type RepoLayoutMode = "page-details" | "page-inline";

interface RepoLayout {
  readonly line: string;
  readonly place: string;
  readonly placeText: string;
}

const REPO_LAYOUTS: Readonly<Record<RepoLayoutMode, RepoLayout>> = {
  "page-details": {
    line: "w-full min-w-0 max-w-full flex-wrap",
    place: "flex w-full min-w-0 max-w-full flex-wrap",
    placeText: "inline-flex min-w-0 max-w-full",
  },
  "page-inline": {
    line: "min-w-0 max-w-full flex-wrap",
    place: "inline-flex w-[200px] min-w-0 max-w-full",
    placeText: "inline-flex min-w-0 max-w-full",
  },
};

const CLEAR_EXPLAINS = "Clear it, and the issue inherits a repository again";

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
  readonly stopped: Error | undefined;
};

export type RepoSource =
  | { readonly kind: "issue"; readonly key: string }
  | { readonly kind: "project" };

function InheritedWords({
  from,
  page,
}: {
  from: RepoSource | undefined;
  page: PageWords;
}): ReactNode {
  if (from === undefined) return page.CONTROL_LABELS.repository_inherited;
  if (from.kind === "project") return page.CONTROL_LABELS.repository_from_project;
  return (
    <>
      {page.CONTROL_LABELS.repository_from} <span {...page.authorText}>{from.key}</span>
    </>
  );
}

export function RepoControl({
  children,
  disabled = false,
  inheritedFrom,
  inRow = false,
  issueKey,
  project,
  projectsFreshness,
  repo,
  resolvedRepo,
}: {
  children?: (failure: RepoControlFailure) => ReactNode;
  disabled?: boolean;
  inheritedFrom?: RepoSource;
  inRow?: boolean;
  issueKey: string;
  project: string;
  projectsFreshness?: typeof EVENT_FRESH;
  repo: string | null;
  resolvedRepo: string | null;
}): ReactNode {
  const shared = { disabled, issueKey, project, repo, resolvedRepo };
  const page = usePageWords();
  return page === null ? (
    <RepositoryList {...shared} />
  ) : (
    <RepositoryBox
      {...shared}
      inheritedFrom={inheritedFrom}
      inRow={inRow}
      page={page}
      projectsFreshness={projectsFreshness}
    >
      {children}
    </RepositoryBox>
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
    write.failed ? (write.error ?? `Could not update the repository of ${issueKey}.`) : null,
    write.stopped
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
      className={`flex w-full min-w-0 flex-wrap items-center gap-2 text-sm ${textSecondaryOnSurface}`}
    >
      <span className={badgeSelectPageWrapper} {...badgeReachHandlers(() => setWanted(true))}>
        <MultiSelect
          createLabel={(typed) => `Use "${typed}"`}
          disabled={disabled}
          emptyMessage="No repository matches that."
          error={refused ? NOT_OWNER_NAME : failure}
          label={repoControlName(issueKey)}
          loadingMessage={projects.isPending ? "Loading repositories…" : undefined}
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
          triggerDescribedBy={descriptionId}
          triggerLook="bare"
          value={value}
        >
          <span className="flex min-w-0 items-center gap-1">
            <PickerFace
              wordsLook={`${badgeSelectCutBadge} font-mono ${tone.bg} ${tone.text}`}
              wordsTitle={resolvedRepo === null ? undefined : description}
            >
              {shown}
            </PickerFace>
          </span>
        </MultiSelect>
        <span className="sr-only" id={descriptionId}>
          {description}
        </span>
      </span>
      {failure === null ? null : (
        <QueryError
          error={projects.error}
          message={failure}
          onRetry={() => projects.refetch()}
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
  children: sayFailure,
  disabled,
  inheritedFrom,
  inRow,
  issueKey,
  page,
  project,
  projectsFreshness,
  repo: hostRepo,
  resolvedRepo: hostResolvedRepo,
}: {
  children?: (failure: RepoControlFailure) => ReactNode;
  disabled: boolean;
  inheritedFrom: RepoSource | undefined;
  inRow: boolean;
  issueKey: string;
  page: PageWords;
  project: string;
  projectsFreshness?: typeof EVENT_FRESH;
  repo: string | null;
  resolvedRepo: string | null;
}): ReactNode {
  const [draft, setDraft] = useState<string | null>(null);
  const [refused, setRefused] = useState(false);
  const [opened, setOpened] = useState(false);
  const write = useIssueRepo(issueKey, hostRepo);
  const refusal = refused
    ? NOT_OWNER_NAME
    : write.failed
      ? (write.error ?? `Could not update the repository of ${issueKey}.`)
      : null;
  useDetailsRefusal(refusal, refused ? undefined : write.stopped);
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
    resolvedRepo === null ? (
      page.CONTROL_LABELS.no_repository
    ) : (
      <>
        <span {...page.authorText}>{resolvedRepo}</span>
        {repo === null ? (
          <>
            , <InheritedWords from={inheritedFrom} page={page} />
          </>
        ) : null}
      </>
    );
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
  const showsText = inRow && !opened && draft === null && !write.pending;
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
  const layout = REPO_LAYOUTS[inRow ? "page-details" : "page-inline"];
  const closed = refusedFor(disabled ? page.STATE_LINES.closed : undefined);
  return (
    <div
      className={`flex ${layout.line} items-center gap-2 text-sm ${inRow ? pageInkText : pageMutedText}`}
    >
      {inRow ? null : (
        <span className="font-medium" {...page.pageChrome}>
          {`${page.PROPERTY_LABELS.repository}:`}
        </span>
      )}
      {showsNone ? (
        <ValueTextControl
          aria-label={repoTextControlName(issueKey, { resolvedRepo, words: page })}
          ref={noneControl}
          tone="none"
          {...opensBox}
          {...closed}
          {...page.pageChrome}
        >
          {page.CONTROL_LABELS.none}
        </ValueTextControl>
      ) : (
        // biome-ignore lint/a11y/noStaticElementInteractions: the place takes no key of its own; it only hears an Escape the box or its clear control inside it sends up, so it needs no role.
        <span
          className={`relative ${showsText ? layout.placeText : `${layout.place} ${CONTROL_GAP}`} items-center`}
          onKeyDown={
            showsText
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
            <ValueTextControl
              aria-describedby={descriptionId}
              aria-label={repoTextControlName(issueKey, { resolvedRepo, words: page })}
              ref={textControl}
              tone={repo === null ? "inherited" : "own"}
              {...opensBox}
              {...closed}
              {...page.authorText}
            >
              <span className="block font-mono text-xs">{resolvedRepo}</span>
            </ValueTextControl>
          ) : (
            <>
              <PageField
                autoComplete="off"
                describedBy={descriptionId}
                disabled={disabled}
                invalid={refused}
                label={repoControlName(issueKey)}
                list={suggestionsId}
                listArrowHidden
                mono
                onBlur={(event) => {
                  if (
                    document.hasFocus() &&
                    place.current?.contains(event.relatedTarget) !== true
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
                  if (event.key !== "Enter" || inputMethodKey(event)) return;
                  event.preventDefault();
                  commit();
                }}
                onMouseDown={(event) => event.stopPropagation()}
                onPointerDown={(event) => event.stopPropagation()}
                onTouchStart={(event) => event.stopPropagation()}
                pattern={GITHUB_REPOSITORY_NAME_PATTERN}
                placeholder={resolvedRepo ?? "owner/name"}
                ref={box}
                spellCheck={false}
                value={draft ?? repo ?? ""}
                {...{ [CONTROL_NAME_ATTRIBUTE]: repoControlName(issueKey) }}
              />
              {repo === null ? null : (
                <PaletteScope name="page">
                  <IconButton
                    {...closed}
                    aria-describedby={clearDescriptionId}
                    icon="close"
                    label={`Clear the repository of ${issueKey}`}
                    onBlur={(event) => {
                      if (
                        document.hasFocus() &&
                        place.current?.contains(event.relatedTarget) !== true
                      ) {
                        focusHeld.current = false;
                        setOpened(false);
                      }
                    }}
                    onClick={() => {
                      box.current?.focus();
                      restore();
                      write.submit(null);
                      setOpened(false);
                    }}
                    onFocus={() => {
                      focusHeld.current = true;
                    }}
                    onMouseDown={(event) => event.preventDefault()}
                  />
                </PaletteScope>
              )}
              <datalist id={suggestionsId}>
                {defaultRepo === undefined ? null : <option value={defaultRepo} />}
              </datalist>
            </>
          )}
          {}
          <span className="sr-only" id={descriptionId} {...page.pageChrome}>
            {description}
          </span>
          {repo === null || showsText ? null : (
            <span className="sr-only" id={clearDescriptionId} {...page.pageChrome}>
              {CLEAR_EXPLAINS}
            </span>
          )}
        </span>
      )}
      {}
      {resolvedRepo === null || repo !== null ? null : (
        <span aria-hidden="true" className="text-xs" {...page.pageChrome}>
          <InheritedWords from={inheritedFrom} page={page} />
        </span>
      )}
      {refused ? (
        <p className={pageFailedText} role="alert" {...page.pageChrome}>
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
            stopped: write.stopped,
          })
        : null}
    </div>
  );
}
