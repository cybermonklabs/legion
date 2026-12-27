import { GITHUB_REPOSITORY_NAME_PATTERN } from "@legion/contracts/github-repository-names";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";

import { api, apiErrorMessage, isSourceNotFound, removedEvenIfGone } from "../../api/client";
import { useErrorReplaces } from "../../api/page-error";
import { architectureSourcesQuery, projectsQuery } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import { pressOfWrite } from "../../components/focus-place";
import { heldField, heldOrDisabled, heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import {
  TableBody,
  TableCell,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../components/TableShell";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { dangerHoverText, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import {
  refusedNote,
  stoppedNote,
  useKeyedWrite,
  useRefusalOfSubject,
} from "../writes/useKeyedWrite";
import { settingsFieldLabel, settingsMonoInput, settingsSubmitButton } from "./classes";
import { NoProjectPicked, ProjectSelect } from "./ProjectSelect";

interface SourceKey {
  readonly project: string;
  readonly repo: string;
}

function sourceName(source: SourceKey): string {
  return `the architecture source ${source.repo} for ${source.project}`;
}

export const ARCHITECTURE_SOURCES_HEADING_ID = "architecture-sources-heading";

export function ArchitectureSourcesSection(): ReactNode {
  const queryClient = useQueryClient();
  const [project, setProject] = useState("");
  const [projectMissing, setProjectMissing] = useState(false);
  const [repository, setRepository] = useState("");
  const [branch, setBranch] = useState("main");
  const submitGuard = useSubmitGuard();
  const readKey = architectureSourcesQuery().queryKey;
  const sources = useQuery(architectureSourcesQuery());
  const sourcesReplaced = useErrorReplaces(readKey)(sources);
  const projects = useQuery(projectsQuery());
  const projectsReplaced = useErrorReplaces(projectsQuery().queryKey)(projects);
  const saveSource = useKeyedWrite({
    inline: true,
    label: (input: { project: string; repo: string; branch: string }) =>
      `${input.project}'s architecture source ${input.repo}`,
    method: "PUT",
    write: (input, bounds) =>
      api.putArchitectureSource(input.project, input.repo, { branch: input.branch }, bounds),
    onSettled: () => submitGuard.release(),
    onSuccess: () => {
      const read = queryClient.invalidateQueries({ queryKey: readKey });
      setProject("");
      setRepository("");
      setBranch("main");
      return read;
    },
  });
  const [, holdThrough] = useReadBound(readKey);
  const deleteSource = useKeyedWrite({
    label: (source: SourceKey) => `${source.project}'s architecture source ${source.repo} removed`,
    method: "DELETE",
    write: (source, bounds) =>
      removedEvenIfGone(
        api.deleteArchitectureSource(source.project, source.repo, bounds),
        isSourceNotFound
      ),
    onMutate: pressOfWrite,
    onSuccess: (_result, _source, press) =>
      holdThrough(invalidateWaitingForPaused(queryClient, readKey), press),
  });
  const refreshSource = useKeyedWrite({
    label: (source: SourceKey) =>
      `Refresh of ${source.project}'s architecture source ${source.repo}`,
    method: "POST",
    write: (source, bounds) => api.syncArchitectureSource(source.project, source.repo, bounds),
    onSettled: () => queryClient.invalidateQueries({ queryKey: readKey }),
  });
  const formHeld = saveSource.isPending || deleteSource.isPending;
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (formHeld) return;
    if (project === "") {
      setProjectMissing(true);
      return;
    }
    submitGuard.guard(() => saveSource.mutate({ branch, project, repo: repository }));
  };
  const listed = (source: SourceKey) =>
    sources.data?.some((row) => row.project === source.project && row.repo === source.repo) ===
    true;
  const deleteRefused = useRefusalOfSubject(deleteSource, listed)
    ? deleteSource.variables
    : undefined;
  const refreshRefused = useRefusalOfSubject(refreshSource, listed)
    ? refreshSource.variables
    : undefined;

  return (
    <section aria-labelledby={ARCHITECTURE_SOURCES_HEADING_ID}>
      <h2
        className={`text-xl font-semibold ${textPrimaryOnCanvas}`}
        id={ARCHITECTURE_SOURCES_HEADING_ID}
      >
        Architecture sources
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        A project can import its architecture documents from several repositories, each on one
        branch. Its component model is every source's components together, so a component id must
        not repeat across a project's sources. Saving verifies the Dispatch GitHub App can read the
        repository and that the branch exists in it (a branch name, not a commit or tag); saving a
        repository the project already has changes its branch.
      </p>

      {sources.isPending || projects.isPending ? (
        <p className={`mt-6 ${textMutedOnCanvas}`}>Loading architecture sources…</p>
      ) : null}
      {sourcesReplaced || projectsReplaced ? (
        <div className="mt-6">
          <QueryError
            message="Couldn't load architecture sources."
            onRetry={() => {
              if (sourcesReplaced) void sources.refetch();
              if (projectsReplaced) void projects.refetch();
            }}
            retrying={sources.isFetching || projects.isFetching}
          />
        </div>
      ) : null}
      {sourcesReplaced ||
      projectsReplaced ||
      sources.data === undefined ||
      projects.data === undefined ? null : (
        <>
          <RefreshFailed
            className="mt-6"
            reads={[sources, projects]}
            what="the architecture sources"
          />
          <TableShell
            className="mt-6"
            holdsControls={sources.data.length > 0}
            label="Architecture sources"
          >
            <TableHead>
              <TableHeadCell>Project</TableHeadCell>
              <TableHeadCell>Repository</TableHeadCell>
              <TableHeadCell>Branch</TableHeadCell>
              <TableHeadCell>Status</TableHeadCell>
              <TableHeadCell>
                <span className="sr-only">Actions</span>
              </TableHeadCell>
            </TableHead>
            <TableBody>
              {sources.data.length === 0 ? (
                <TableEmpty colSpan={5}>No architecture sources yet.</TableEmpty>
              ) : (
                sources.data.map((source) => (
                  <TableRow key={`${source.project} ${source.repo}`}>
                    <TableCell mono tone="primary">
                      {source.project}
                    </TableCell>
                    <TableCell mono tone="primary">
                      {source.repo}
                    </TableCell>
                    <TableCell mono tone="secondary">
                      {source.branch}
                    </TableCell>
                    <TableCell tone="secondary">
                      {source.last_error !== null ? (
                        <>
                          <span className={dangerText}>{source.last_error}</span>
                          {source.last_commit !== null ? (
                            <div className={textMutedOnSurface}>
                              Previous model stays up at{" "}
                              <span className="font-mono">{source.last_commit.slice(0, 12)}</span>
                              {` · ${componentCount(source.components)}`}
                            </div>
                          ) : null}
                        </>
                      ) : source.last_commit !== null ? (
                        <>
                          Synced{" "}
                          <span className="font-mono">{source.last_commit.slice(0, 12)}</span>
                          {` · ${componentCount(source.components)}`}
                          {source.last_sync_at !== null ? (
                            <>
                              {" "}
                              <Timestamp at={source.last_sync_at} className={textMutedOnSurface} />
                            </>
                          ) : null}
                        </>
                      ) : (
                        "Access verified"
                      )}
                    </TableCell>
                    {}
                    <TableCell align="right">
                      <button
                        aria-label={`Refresh architecture source ${source.repo} for ${source.project}`}
                        className={`mr-4 font-medium refused:cursor-not-allowed refused:opacity-50 ${linkText} ${linkHoverText}`}
                        {...heldPress(
                          refreshSource.isPending || deleteSource.isPending || saveSource.isPending,
                          () => refreshSource.mutate({ project: source.project, repo: source.repo })
                        )}
                        type="button"
                      >
                        {refreshSource.isPending &&
                        refreshSource.variables.project === source.project &&
                        refreshSource.variables.repo === source.repo
                          ? "Refreshing…"
                          : "Refresh"}
                      </button>
                      <button
                        aria-label={`Delete architecture source ${source.repo} for ${source.project}`}
                        className={`font-medium refused:cursor-not-allowed refused:opacity-50 ${dangerText} ${dangerHoverText}`}
                        {...heldPress(deleteSource.isPending || saveSource.isPending, () =>
                          deleteSource.mutate({ project: source.project, repo: source.repo })
                        )}
                        type="button"
                      >
                        Delete
                      </button>
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </TableShell>

          <form
            className={`mt-6 grid gap-4 rounded-xl border p-4 sm:grid-cols-2 sm:items-end ${borderDefault}`}
            onSubmit={submit}
          >
            <ProjectSelect
              disabled={saveSource.isPending}
              label="Source project"
              onChange={(picked) => {
                setProject(picked);
                setProjectMissing(false);
              }}
              projects={projects.data}
              value={project}
            />
            <label className={settingsFieldLabel} htmlFor="architecture-source-repository">
              Source repository
              <input
                {...heldField(saveSource.isPending)}
                className={settingsMonoInput}
                id="architecture-source-repository"
                onChange={(event) => setRepository(event.target.value)}
                pattern={GITHUB_REPOSITORY_NAME_PATTERN}
                placeholder="owner/repo"
                required
                title={repository === "" ? undefined : repository}
                value={repository}
              />
            </label>
            <label className={settingsFieldLabel} htmlFor="architecture-source-branch">
              Branch
              <input
                {...heldField(saveSource.isPending)}
                className={settingsMonoInput}
                id="architecture-source-branch"
                onChange={(event) => setBranch(event.target.value)}
                required
                title={branch === "" ? undefined : branch}
                value={branch}
              />
            </label>
            <button
              {...heldOrDisabled(formHeld, false)}
              className={settingsSubmitButton}
              type="submit"
            >
              Add source
            </button>
          </form>
          {projectMissing ? <NoProjectPicked /> : null}
          {saveSource.isError ? (
            <div className="mt-4">
              <QueryError
                message={
                  stoppedNote(saveSource, "the architecture source", "saved") ??
                  apiErrorMessage(saveSource.error, "Couldn't save the architecture source.")
                }
                onRetry={() => submitGuard.retryLast(saveSource)}
                retrying={saveSource.isPending}
              />
            </div>
          ) : null}
          {deleteRefused === undefined ? null : (
            <div className="mt-4">
              <QueryError
                message={
                  stoppedNote(
                    deleteSource,
                    `the removal of ${sourceName(deleteRefused)}`,
                    "made"
                  ) ?? `Couldn't delete ${sourceName(deleteRefused)}.`
                }
                onRetry={deleteSource.retry}
                retrying={deleteSource.isPending}
              />
            </div>
          )}
          {refreshRefused === undefined ? null : (
            <div className="mt-4">
              <QueryError
                message={
                  stoppedNote(
                    refreshSource,
                    `the refresh of ${sourceName(refreshRefused)}`,
                    "made"
                  ) ?? refusedNote(`refresh ${sourceName(refreshRefused)}`, refreshSource.error)
                }
                onRetry={refreshSource.retry}
                retrying={refreshSource.isPending}
              />
            </div>
          )}
        </>
      )}
    </section>
  );
}

function componentCount(count: number): string {
  return count === 1 ? "1 component" : `${count} components`;
}
