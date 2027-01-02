import type { ArchitectureSource } from "@legion/contracts";
import { GITHUB_REPOSITORY_NAME_PATTERN } from "@legion/contracts/github-repository-names";
import { Button, Field, Input } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";
import { api, apiErrorMessage, isSourceNotFound, removedEvenIfGone } from "../../api/client";
import { projectArchitectureSourcesQuery } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { holdReadThrough } from "../../api/read-bound";
import { pressOfWrite } from "../../components/focus-place";
import { armHeldClick, heldField, heldPress } from "../../components/held-press";
import { FactCell, ListTable, listTable, NameCell } from "../../components/ListTable";
import { Timestamp } from "../../components/list/age";
import { QueryError } from "../../components/QueryError";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { dangerText } from "../../theme/shell-classes";
import { AppDialogActions } from "../shell/AppDialog";
import { ModalForm } from "../shell/ModalForm";
import { writeFailure } from "../writes/keyed-write";
import { refusedNote, useDrawn, useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";
import { ListSection, SHORT_PAGES } from "./setting-parts";

type LastRead = "Failed" | "Not yet" | "Read";

function lastRead({ last_error, last_sync_at }: ArchitectureSource): LastRead {
  if (last_error !== null) return "Failed";
  return last_sync_at === null ? "Not yet" : "Read";
}

function LastReadWords({ source }: { readonly source: ArchitectureSource }): ReactNode {
  const read = lastRead(source);
  if (read === "Failed") {
    return (
      <span className={dangerText} title={source.last_error ?? undefined}>
        Failed
      </span>
    );
  }
  return source.last_sync_at === null ? read : <Timestamp at={source.last_sync_at} />;
}

const REPOSITORIES = listTable<ArchitectureSource>({
  acts: 168,
  address: {
    ...SHORT_PAGES,
    prefix: "repositories",
    sorting: [{ desc: false, id: "repository" }],
  },
  columns: [
    {
      by: ({ repo }) => repo,
      cell: (source) => (
        <NameCell
          facts={[
            source.branch,
            `components: ${source.components}`,
            <LastReadWords key="read" source={source} />,
          ]}
          name={source.repo}
        />
      ),
      header: "Repository",
      id: "repository",
      min: 140,
      pinned: true,
      size: 216,
      text: ({ repo }) => repo,
    },
    {
      by: ({ branch }) => branch,
      cell: ({ branch }) => <FactCell>{branch}</FactCell>,
      header: "Branch",
      id: "branch",
      min: 80,
      size: 88,
    },
    {
      by: ({ components }) => components,
      cell: ({ components }) => <FactCell numeric>{components}</FactCell>,
      header: "Components",
      id: "components",
      min: 104,
      numeric: true,
      size: 112,
    },
    {
      by: ({ last_sync_at }) => last_sync_at ?? "",
      cell: (source) => (
        <FactCell>
          <LastReadWords source={source} />
        </FactCell>
      ),
      header: "Last read",
      id: "read",
      min: 108,
      size: 128,
      values: (source) => [lastRead(source)],
    },
  ],
  fills: "repository",
  getRowId: ({ repo }) => repo,
  id: "repositories",
  many: "repositories",
  matches: ({ branch, repo }, search) =>
    `${repo} ${branch}`.toLowerCase().includes(search.trim().toLowerCase()),
  one: "repository",
  pageKeys: false,
  pageScrolls: true,
});

function failedWords(sources: readonly ArchitectureSource[]): string | undefined {
  const failed = sources.filter(({ last_error }) => last_error !== null);
  const first = failed[0];
  if (first === undefined) return undefined;
  const many = failed.length === 1 ? "" : `${failed.length} repositories failed. `;
  const stays =
    first.last_commit === null ? "" : ` The model of ${first.last_commit.slice(0, 12)} stays up.`;
  return `${many}${first.repo}: ${first.last_error?.replace(/\.?$/, ".")}${stays}`;
}

export function ArchitectureRepositories({
  mayChange,
  project,
}: {
  readonly mayChange: boolean;
  readonly project: string;
}): ReactNode {
  const queryClient = useQueryClient();
  const query = projectArchitectureSourcesQuery(project);
  const sources = useQuery(query);
  const [adding, setAdding] = useState(false);
  const reread = () => void queryClient.invalidateQueries({ queryKey: query.queryKey });
  const remove = useKeyedWrite({
    label: (repo: string) => `${project}'s architecture repository ${repo} removed`,
    method: "DELETE",
    onMutate: pressOfWrite,
    onSuccess: (_result, _repo, press) =>
      holdReadThrough(
        queryClient,
        query.queryKey,
        invalidateWaitingForPaused(queryClient, query.queryKey),
        press
      ),
    write: (repo, bounds) =>
      removedEvenIfGone(api.deleteArchitectureSource(project, repo, bounds), isSourceNotFound),
  });
  const refresh = useKeyedWrite({
    label: (repo: string) => `Refresh of ${project}'s architecture repository ${repo}`,
    method: "POST",
    onSettled: reread,
    write: (repo, bounds) => api.syncArchitectureSource(project, repo, bounds),
  });
  const listed = (repo: string) => sources.data?.some((source) => source.repo === repo) === true;
  const removeRefused = useRefusalOfSubject(remove, listed) ? remove.variables : undefined;
  const refreshRefused = useRefusalOfSubject(refresh, listed) ? refresh.variables : undefined;
  const failures = [
    removeRefused === undefined
      ? undefined
      : {
          ...writeFailure(
            remove,
            `the removal of ${removeRefused}`,
            "made",
            `Couldn't remove ${removeRefused}.`
          ),
          write: remove,
        },
    refreshRefused === undefined
      ? undefined
      : {
          ...writeFailure(
            refresh,
            `the refresh of ${refreshRefused}`,
            "made",
            refusedNote(`refresh ${refreshRefused}`, refresh.error)
          ),
          write: refresh,
        },
  ].filter((failure) => failure !== undefined);
  const failed = failedWords(sources.data ?? []);
  return (
    <ListSection
      add={
        mayChange ? (
          <Button
            aria-label="Add a repository"
            onClick={(event) => {
              armHeldClick(event);
              setAdding(true);
            }}
            variant="plain"
          >
            + Add a repository
          </Button>
        ) : undefined
      }
      count={sources.data?.length}
      title="Architecture repositories"
    >
      <ListTable
        acts={
          mayChange
            ? ({ repo }) => {
                const refreshing = refresh.isPending && refresh.variables === repo;
                const busy = remove.isPending || refreshing;
                return (
                  <>
                    <Button
                      aria-label={`Refresh ${repo}`}
                      onClick={
                        heldPress(remove.isPending || refresh.isPending, () => refresh.mutate(repo))
                          .onClick
                      }
                      pending={busy}
                      refused={
                        busy || !refresh.isPending ? undefined : "Another repository is refreshing."
                      }
                      variant="row"
                    >
                      {refreshing ? "Refreshing…" : "Refresh"}
                    </Button>
                    <Button
                      aria-label={`Remove ${repo}`}
                      onClick={heldPress(remove.isPending, () => remove.mutate(repo)).onClick}
                      pending={remove.isPending}
                      variant="row"
                    >
                      Remove
                    </Button>
                  </>
                );
              }
            : undefined
        }
        empty={sources.data?.length === 0 ? "No repositories." : "No repository matches."}
        kind={REPOSITORIES}
        label="Architecture repositories"
        notice={
          failed === undefined && failures.length === 0 ? undefined : (
            <>
              {failed === undefined ? null : (
                <p className={`text-xs wrap-anywhere ${dangerText}`} role="status">
                  {failed}
                </p>
              )}
              {failures.map(({ message, retryable, write }) => (
                <QueryError
                  key={message}
                  message={message}
                  onRetry={retryable ? write.retry : undefined}
                  retrying={write.isPending}
                />
              ))}
            </>
          )
        }
        read={sources}
        rowLabel={({ repo }) => repo}
        rows={sources.data}
      />
      {adding ? (
        <AddRepositoryDialog
          onClose={() => setAdding(false)}
          onSaved={() => {
            reread();
            setAdding(false);
          }}
          project={project}
        />
      ) : null}
    </ListSection>
  );
}

function AddRepositoryDialog({
  onClose,
  onSaved,
  project,
}: {
  readonly onClose: () => void;
  readonly onSaved: () => void;
  readonly project: string;
}): ReactNode {
  const first = useRef<HTMLInputElement>(null);
  const [repo, setRepo] = useState("");
  const [branch, setBranch] = useState("main");
  const submitGuard = useSubmitGuard();
  const drawn = useDrawn(project);
  const save = useKeyedWrite({
    inline: () => drawn.current === project,
    label: (input: { readonly branch: string; readonly repo: string }) =>
      `${project}'s architecture repository ${input.repo}`,
    method: "PUT",
    onSettled: () => submitGuard.release(),
    onSuccess: onSaved,
    write: (input, bounds) =>
      api.putArchitectureSource(project, input.repo, { branch: input.branch }, bounds),
  });
  const failure = writeFailure(
    save,
    "the repository",
    "saved",
    apiErrorMessage(save.error, "Couldn't add the repository.")
  );
  return (
    <ModalForm
      initialFocusRef={first}
      onCancel={onClose}
      onSubmit={(event) => {
        event.preventDefault();
        submitGuard.guard(() => save.mutate({ branch, repo }));
      }}
      title="Add a repository"
    >
      <Field label="Repository">
        <Input
          {...heldField(save.isPending)}
          autoComplete="off"
          mono
          onChange={(event) => setRepo(event.target.value)}
          pattern={GITHUB_REPOSITORY_NAME_PATTERN}
          placeholder="owner/name"
          ref={first}
          required
          spellCheck={false}
          title={repo === "" ? undefined : repo}
          value={repo}
        />
      </Field>
      <Field label="Branch">
        <Input
          {...heldField(save.isPending)}
          autoComplete="off"
          mono
          onChange={(event) => setBranch(event.target.value)}
          required
          spellCheck={false}
          title={branch === "" ? undefined : branch}
          value={branch}
        />
      </Field>
      {save.isError ? (
        <QueryError
          message={failure.message}
          onRetry={failure.retryable ? () => submitGuard.retryLast(save) : undefined}
          retrying={save.isPending}
        />
      ) : null}
      <AppDialogActions>
        <Button onClick={onClose}>Cancel</Button>
        <Button pending={save.isPending} type="submit" variant="primary">
          Add
        </Button>
      </AppDialogActions>
    </ModalForm>
  );
}
