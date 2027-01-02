import type { ArchitectureSource } from "@legion/contracts";
import { GITHUB_REPOSITORY_NAME_PATTERN } from "@legion/contracts/github-repository-names";
import { Button, Field, Input } from "@legion/design/ui";
import { type QueryKey, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";
import { api, apiErrorMessage, isSourceNotFound, removedEvenIfGone } from "../../api/client";
import { usePageRead, usePageReads } from "../../api/page-error";
import { projectArchitectureSourcesQuery, projectsQuery } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { holdReadThrough } from "../../api/read-bound";
import { pressOfWrite } from "../../components/focus-place";
import { armHeldClick, heldField, heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { PageError } from "../../components/PageError";
import { NoProjectPicked, ProjectSelect } from "../../components/ProjectSelect";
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
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { writeFailure } from "../writes/keyed-write";
import { refusedNote, useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";

interface SourceKey {
  readonly project: string;
  readonly repo: string;
}

function sourcesKey(project: string): QueryKey {
  return projectArchitectureSourcesQuery(project).queryKey;
}

function sourceName(source: SourceKey): string {
  return `the architecture source ${source.repo} for ${source.project}`;
}

export const ARCHITECTURE_SOURCES_HEADING_ID = "architecture-sources-heading";
const SOURCES_LOADING = "Loading architecture sources…";

export function ArchitectureSourcesSection(): ReactNode {
  const queryClient = useQueryClient();
  const [project, setProject] = useState("");
  const [projectMissing, setProjectMissing] = useState(false);
  const [repository, setRepository] = useState("");
  const [branch, setBranch] = useState("main");
  const submitGuard = useSubmitGuard();
  const projects = useQuery(projectsQuery());
  const projectsRead = usePageRead(projectsQuery().queryKey, projects);
  const queries = (projects.data ?? []).map(({ key }) => projectArchitectureSourcesQuery(key));
  const sources = useQueries({ queries });
  const sourceReads = usePageReads(
    queries.map(({ queryKey }) => queryKey),
    sources
  );
  const known = sources.flatMap(({ data }) => data ?? []);
  const rows = sources.flatMap(({ data }, at) => (sourceReads[at]?.replaced ? [] : (data ?? [])));
  const loading = sourceReads.some(({ kind }) => kind === "loading");
  const unread = sourceReads.some(({ replaced }) => replaced);
  const [opened, setOpened] = useState(false);
  if (!opened && projects.data !== undefined && !loading) setOpened(true);
  const saveSource = useKeyedWrite({
    inline: true,
    label: (input: { project: string; repo: string; branch: string }) =>
      `${input.project}'s architecture source ${input.repo}`,
    method: "PUT",
    write: (input, bounds) =>
      api.putArchitectureSource(input.project, input.repo, { branch: input.branch }, bounds),
    onSettled: () => submitGuard.release(),
    onSuccess: (_result, { project: saved }) => {
      void queryClient.invalidateQueries({ queryKey: sourcesKey(saved) });
      setProject("");
      setRepository("");
      setBranch("main");
    },
  });
  const deleteSource = useKeyedWrite({
    label: (source: SourceKey) => `${source.project}'s architecture source ${source.repo} removed`,
    method: "DELETE",
    write: (source, bounds) =>
      removedEvenIfGone(
        api.deleteArchitectureSource(source.project, source.repo, bounds),
        isSourceNotFound
      ),
    onMutate: pressOfWrite,
    onSuccess: (_result, source, press) => {
      const readKey = sourcesKey(source.project);
      return holdReadThrough(
        queryClient,
        readKey,
        invalidateWaitingForPaused(queryClient, readKey),
        press
      );
    },
  });
  const refreshSource = useKeyedWrite({
    label: (source: SourceKey) =>
      `Refresh of ${source.project}'s architecture source ${source.repo}`,
    method: "POST",
    write: (source, bounds) => api.syncArchitectureSource(source.project, source.repo, bounds),
    onSettled: (_result, _error, source) =>
      void queryClient.invalidateQueries({ queryKey: sourcesKey(source.project) }),
  });
  const formHeld = saveSource.isPending || deleteSource.isPending;
  const writes = (write: { isPending: boolean; variables?: SourceKey }, source: SourceKey) =>
    write.isPending &&
    write.variables?.project === source.project &&
    write.variables.repo === source.repo;
  const refreshing = (source: SourceKey) => writes(refreshSource, source);
  const deleting = (source: SourceKey) => writes(deleteSource, source);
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
    known.some((row) => row.project === source.project && row.repo === source.repo);
  const deleteRefused = useRefusalOfSubject(deleteSource, listed)
    ? deleteSource.variables
    : undefined;
  const refreshRefused = useRefusalOfSubject(refreshSource, listed)
    ? refreshSource.variables
    : undefined;
  const saveFailure = writeFailure(
    saveSource,
    "the architecture source",
    "saved",
    apiErrorMessage(saveSource.error, "Couldn't save the architecture source.")
  );
  const deleteFailure =
    deleteRefused === undefined
      ? undefined
      : writeFailure(
          deleteSource,
          `the removal of ${sourceName(deleteRefused)}`,
          "made",
          `Couldn't delete ${sourceName(deleteRefused)}.`
        );
  const refreshFailure =
    refreshRefused === undefined
      ? undefined
      : writeFailure(
          refreshSource,
          `the refresh of ${sourceName(refreshRefused)}`,
          "made",
          refusedNote(`refresh ${sourceName(refreshRefused)}`, refreshSource.error)
        );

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
        not repeat across a project's sources. Saving a new source, or another branch for one the
        project has, verifies that the Dispatch GitHub App can read the repository and that the
        branch exists in it (a branch name, not a commit or tag). Refresh verifies a saved source
        again.
      </p>

      {!projectsRead.replaced && (!opened || projects.data === undefined) ? (
        <p className={`mt-6 ${textMutedOnCanvas}`}>{SOURCES_LOADING}</p>
      ) : null}
      {projectsRead.replaced ? (
        <div className="mt-6">
          <PageError message="Couldn't load architecture sources." reads={[projectsRead]} />
        </div>
      ) : null}
      {!projectsRead.replaced && opened && projects.data !== undefined ? (
        <>
          <RefreshFailed
            className="mt-6"
            reads={[projectsRead, ...sourceReads]}
            what="the architecture sources"
          />
          {rows.length > 0 || !unread ? (
            <TableShell
              className="mt-6"
              holdsControls={rows.length > 0}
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
                {rows.length === 0 ? (
                  <TableEmpty colSpan={5}>
                    {loading ? SOURCES_LOADING : "No architecture sources yet."}
                  </TableEmpty>
                ) : (
                  rows.map((source) => {
                    const busy = formHeld || refreshing(source);
                    return (
                      <TableRow key={`${source.project} ${source.repo}`}>
                        <TableCell tone="primary">
                          <code className="font-mono">{source.project}</code>
                        </TableCell>
                        <TableCell tone="primary">
                          <code className="font-mono">{source.repo}</code>
                        </TableCell>
                        <TableCell tone="secondary">
                          <code className="font-mono">{source.branch}</code>
                        </TableCell>
                        <TableCell tone="secondary">
                          {source.last_error !== null ? (
                            <>
                              <span className={dangerText}>{source.last_error}</span>
                              {source.last_commit !== null ? (
                                <div className={textMutedOnSurface}>
                                  Previous model stays up at{" "}
                                  <code className="font-mono">
                                    {source.last_commit.slice(0, 12)}
                                  </code>
                                  {` · ${componentCount(source.components)}`}
                                </div>
                              ) : null}
                            </>
                          ) : source.last_commit !== null ? (
                            <>
                              Synced{" "}
                              <code className="font-mono">{source.last_commit.slice(0, 12)}</code>
                              {` · ${componentCount(source.components)}`}
                              {source.last_sync_at !== null ? (
                                <>
                                  {" "}
                                  <Timestamp
                                    at={source.last_sync_at}
                                    className={textMutedOnSurface}
                                  />
                                </>
                              ) : null}
                            </>
                          ) : (
                            "Access verified"
                          )}
                        </TableCell>
                        {}
                        <TableCell align="right">
                          <div className="flex items-center justify-end gap-4">
                            <Button
                              aria-label={`${refreshing(source) ? "Refreshing" : "Refresh"} architecture source ${source.repo} for ${source.project}`}
                              onClick={
                                heldPress(formHeld || refreshSource.isPending, () =>
                                  refreshSource.mutate({
                                    project: source.project,
                                    repo: source.repo,
                                  })
                                ).onClick
                              }
                              pending={busy}
                              refused={
                                busy || !refreshSource.isPending
                                  ? undefined
                                  : "Another source is refreshing."
                              }
                              variant="link"
                            >
                              {refreshing(source) ? "Refreshing…" : "Refresh"}
                            </Button>
                            <Button
                              aria-label={`${deleting(source) ? "Deleting" : "Delete"} architecture source ${source.repo} for ${source.project}`}
                              onClick={
                                heldPress(formHeld, () =>
                                  deleteSource.mutate({
                                    project: source.project,
                                    repo: source.repo,
                                  })
                                ).onClick
                              }
                              pending={formHeld}
                              variant="link-danger"
                            >
                              {deleting(source) ? "Deleting…" : "Delete"}
                            </Button>
                          </div>
                        </TableCell>
                      </TableRow>
                    );
                  })
                )}
              </TableBody>
            </TableShell>
          ) : null}
          {unread ? (
            <div className="mt-6">
              <PageError message="Couldn't load architecture sources." reads={sourceReads} />
            </div>
          ) : null}

          <form
            className={`mt-6 grid gap-4 rounded-lg border p-4 sm:grid-cols-2 sm:items-end ${borderDefault}`}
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
            <Field label="Source repository">
              <Input
                {...heldField(saveSource.isPending)}
                mono
                onChange={(event) => setRepository(event.target.value)}
                pattern={GITHUB_REPOSITORY_NAME_PATTERN}
                placeholder="owner/repo"
                required
                title={repository === "" ? undefined : repository}
                value={repository}
              />
            </Field>
            <Field label="Branch">
              <Input
                {...heldField(saveSource.isPending)}
                mono
                onChange={(event) => setBranch(event.target.value)}
                required
                title={branch === "" ? undefined : branch}
                value={branch}
              />
            </Field>
            <Button onClick={armHeldClick} pending={formHeld} type="submit" variant="primary">
              {saveSource.isPending ? "Adding source…" : "Add source"}
            </Button>
          </form>
          {projectMissing ? <NoProjectPicked /> : null}
          {saveSource.isError ? (
            <div className="mt-4">
              <QueryError
                message={saveFailure.message}
                onRetry={
                  saveFailure.retryable ? () => submitGuard.retryLast(saveSource) : undefined
                }
                retrying={saveSource.isPending}
              />
            </div>
          ) : null}
          {deleteFailure === undefined ? null : (
            <div className="mt-4">
              <QueryError
                message={deleteFailure.message}
                onRetry={deleteFailure.retryable ? deleteSource.retry : undefined}
                retrying={deleteSource.isPending}
              />
            </div>
          )}
          {refreshFailure === undefined ? null : (
            <div className="mt-4">
              <QueryError
                message={refreshFailure.message}
                onRetry={refreshFailure.retryable ? refreshSource.retry : undefined}
                retrying={refreshSource.isPending}
              />
            </div>
          )}
        </>
      ) : null}
    </section>
  );
}

function componentCount(count: number): string {
  return count === 1 ? "1 component" : `${count} components`;
}
