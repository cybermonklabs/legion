import type { LegionSetting } from "@legion/contracts";
import { Button, Field, Input } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";
import { api, apiErrorMessage } from "../../api/client";
import { legionDaemonQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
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
import { useIsHuman } from "../../hooks/useIsHuman";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { stoppedNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { useLegionDaemons } from "./useLegionDaemons";

interface DaemonInput {
  readonly project: string;
  readonly state_url: string;
}

type FailedAction = { readonly kind: "save" | "remove" | "input"; readonly message: string };

const DAEMONS_LOADING = "Loading Legion daemons…";
const DAEMONS_FAILED = "Couldn't load the Legion daemons.";

type PreviousDaemon = { previous: LegionSetting | null | undefined };

export function legionStateUrl(raw: string): { readonly url: string; readonly refusal: string } {
  const trimmed = raw.trim().replace(/\/$/, "");
  if (trimmed === "") {
    return { refusal: "state_url is required", url: "" };
  }
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return {
      refusal: "state_url must be an absolute http(s) URL with a host and no path",
      url: "",
    };
  }
  if (
    (parsed.protocol !== "http:" && parsed.protocol !== "https:") ||
    parsed.host === "" ||
    (parsed.pathname !== "" && parsed.pathname !== "/")
  ) {
    return {
      refusal: "state_url must be an absolute http(s) URL with a host and no path",
      url: "",
    };
  }
  if (
    parsed.username !== "" ||
    parsed.password !== "" ||
    trimmed.includes("?") ||
    parsed.hash !== ""
  ) {
    return { refusal: "state_url must carry no user, password, query or fragment", url: "" };
  }
  return { refusal: "", url: trimmed };
}

export function LegionDaemonsSection(): ReactNode {
  const queryClient = useQueryClient();
  const human = useIsHuman();
  const [project, setProject] = useState("");
  const [projectMissing, setProjectMissing] = useState(false);
  const [stateUrl, setStateUrl] = useState("");
  const [failedAction, setFailedAction] = useState<FailedAction>();
  const legion = useLegionDaemons();
  const unread = legion.daemonReads.some(({ replaced }) => replaced);
  const daemonKey = (named: string) => legionDaemonQuery(named).queryKey;
  const saveDaemon = useKeyedWrite<LegionSetting, DaemonInput, PreviousDaemon>({
    method: "PUT",
    write: ({ project: named, state_url: url }, bounds) => api.putLegionDaemon(named, url, bounds),
    inline: true,
    label: ({ project: named }) => `${named}'s Legion daemon`,
    onError: (error, variables, context) => {
      queryClient.setQueryData(daemonKey(variables.project), context?.previous);
      setFailedAction({
        kind: "save",
        message:
          stoppedNote(
            { error, method: "PUT" },
            `the Legion daemon of ${variables.project}`,
            "saved"
          ) ?? apiErrorMessage(error, `Couldn't save ${variables.project}'s Legion daemon.`),
      });
    },
    onMutate: (variables) => {
      const key = daemonKey(variables.project);
      void queryClient.cancelQueries({ exact: true, queryKey: key });
      const previous = queryClient.getQueryData(key);
      if (previous === undefined) return { previous };
      const optimistic: LegionSetting = {
        created_by: previous?.created_by ?? { id: "you", kind: "user" },
        project: variables.project,
        state_url: variables.state_url,
        updated_at: new Date().toISOString(),
      };
      queryClient.setQueryData(key, optimistic);
      return { previous };
    },
    onSuccess: (setting) => {
      if (setting !== null) {
        replaceQueryData(queryClient, daemonKey(setting.project), setting);
      }
      setFailedAction(undefined);
      setProject("");
      setStateUrl("");
    },
    onSettled: (_setting, _error, variables) =>
      queryClient.invalidateQueries({ queryKey: daemonKey(variables.project) }),
  });
  const removeDaemon = useKeyedWrite<void, string, PreviousDaemon>({
    method: "DELETE",
    write: (named: string, bounds) => api.deleteLegionDaemon(named, bounds),
    inline: true,
    label: (named) => `${named}'s Legion daemon removed`,
    onError: (error, named, context) => {
      queryClient.setQueryData(daemonKey(named), context?.previous);
      setFailedAction({
        kind: "remove",
        message:
          stoppedNote(
            { error, method: "DELETE" },
            `the removal of ${named}'s Legion daemon`,
            "made"
          ) ?? apiErrorMessage(error, `Couldn't remove ${named}'s Legion daemon.`),
      });
    },
    onMutate: (named) => {
      const key = daemonKey(named);
      void queryClient.cancelQueries({ exact: true, queryKey: key });
      const previous = queryClient.getQueryData(key);
      queryClient.setQueryData(key, null);
      return { previous };
    },
    onSuccess: () => setFailedAction(undefined),
    onSettled: (_answer, _error, named) =>
      queryClient.invalidateQueries({ queryKey: daemonKey(named) }),
  });

  const retry = () => {
    if (failedAction?.kind === "save") {
      saveDaemon.retry();
      return;
    }
    if (failedAction?.kind === "remove") {
      removeDaemon.retry();
    }
  };
  const writing = saveDaemon.isPending || removeDaemon.isPending;
  const removing = removeDaemon.isPending ? removeDaemon.variables : undefined;
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (writing) return;
    if (project === "") {
      setProjectMissing(true);
      return;
    }
    const { refusal, url } = legionStateUrl(stateUrl);
    if (refusal !== "") {
      setFailedAction({ kind: "input", message: refusal });
      return;
    }
    saveDaemon.mutate({ project, state_url: url });
  };

  return (
    <section aria-labelledby="legion-daemons-heading" data-legion-daemons>
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="legion-daemons-heading">
        Legion
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        Naming a project&apos;s Legion daemon here makes Dispatch record each state change that
        daemon publishes. Dispatch reads the daemon&apos;s whole state only to start that record or
        to check what it recorded; it does not poll the daemon on a timer. No page shows that record
        yet. The address is the daemon&apos;s base URL, with no path: Dispatch reads{" "}
        <code>/legion/v1/state</code> under it. Removing one stops the recording. What was recorded
        stays.
        {human ? "" : " Sign in to name one."}
      </p>

      {legion.projectsRead.replaced ? (
        <div className="mt-6">
          <PageError message={DAEMONS_FAILED} reads={[legion.projectsRead]} />
        </div>
      ) : legion.projects === undefined ? (
        <p className={`mt-6 ${textMutedOnCanvas}`}>{DAEMONS_LOADING}</p>
      ) : (
        <>
          <RefreshFailed
            className="mt-6"
            reads={[legion.projectsRead, ...legion.daemonReads]}
            what="the Legion daemons"
          />
          {legion.daemons.length > 0 || !unread ? (
            <TableShell
              className="mt-6"
              holdsControls={human && legion.daemons.length > 0}
              label="Legion daemons"
            >
              <TableHead>
                <TableHeadCell>Project</TableHeadCell>
                <TableHeadCell>Daemon state URL</TableHeadCell>
                <TableHeadCell>Changed</TableHeadCell>
                {human ? (
                  <TableHeadCell>
                    <span className="sr-only">Actions</span>
                  </TableHeadCell>
                ) : null}
              </TableHead>
              <TableBody>
                {legion.daemons.length === 0 ? (
                  <TableEmpty colSpan={human ? 4 : 3}>
                    {legion.loading ? (
                      DAEMONS_LOADING
                    ) : (
                      <span data-legion-daemons-empty>No project names a Legion daemon yet.</span>
                    )}
                  </TableEmpty>
                ) : (
                  legion.daemons.map((setting) => (
                    <TableRow data-legion-daemon={setting.project} key={setting.project}>
                      <TableCell tone="primary">
                        <code className="font-mono">{setting.project}</code>
                      </TableCell>
                      <TableCell data-legion-daemon-url tone="secondary">
                        <code className="font-mono">{setting.state_url}</code>
                      </TableCell>
                      <TableCell tone="secondary">
                        <Timestamp at={setting.updated_at} className={textMutedOnSurface} />
                      </TableCell>
                      {human ? (
                        <TableCell align="right">
                          <Button
                            aria-label={`${removing === setting.project ? "Removing" : "Remove"} the Legion daemon of ${setting.project}`}
                            onClick={
                              heldPress(writing, () => removeDaemon.mutate(setting.project)).onClick
                            }
                            pending={writing}
                            variant="link-danger"
                          >
                            {removing === setting.project ? "Removing…" : "Remove"}
                          </Button>
                        </TableCell>
                      ) : null}
                    </TableRow>
                  ))
                )}
              </TableBody>
            </TableShell>
          ) : null}
          {unread ? (
            <div className="mt-6">
              <PageError message={DAEMONS_FAILED} reads={legion.daemonReads} />
            </div>
          ) : null}

          {human ? (
            <form
              className={`mt-6 grid gap-4 rounded-lg border p-4 sm:grid-cols-[1fr_1fr_auto] sm:items-end ${borderDefault}`}
              onSubmit={submit}
            >
              <ProjectSelect
                disabled={writing}
                label="Legion project"
                onChange={(picked) => {
                  setProject(picked);
                  setProjectMissing(false);
                }}
                projects={legion.projects}
                value={project}
              />
              <Field label="Legion daemon state URL">
                <Input
                  {...heldField(writing)}
                  mono
                  onChange={(event) => setStateUrl(event.target.value)}
                  placeholder="https://daemon.example"
                  required
                  title={stateUrl === "" ? undefined : stateUrl}
                  value={stateUrl}
                />
              </Field>
              <Button onClick={armHeldClick} pending={writing} type="submit" variant="primary">
                {saveDaemon.isPending ? "Saving Legion daemon…" : "Save Legion daemon"}
              </Button>
            </form>
          ) : null}
          {projectMissing ? <NoProjectPicked /> : null}
          {failedAction !== undefined ? (
            <div className="mt-4">
              <QueryError
                message={failedAction.message}
                onRetry={failedAction.kind === "input" ? undefined : retry}
                retrying={writing}
              />
            </div>
          ) : null}
        </>
      )}
    </section>
  );
}
