import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";

import { api, apiErrorMessage } from "../../api/client";
import { legionDaemonQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { LegionSetting } from "../../api/types";
import { heldField, heldOrDisabled, heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { QueryError, retryOver } from "../../components/QueryError";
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
import { dangerHoverText, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { settingsFieldLabel, settingsMonoInput, settingsSubmitButton } from "./classes";
import { NoProjectPicked, ProjectSelect } from "./ProjectSelect";
import { useLegionDaemons } from "./useLegionDaemons";

interface DaemonInput {
  readonly project: string;
  readonly state_url: string;
}

type FailedAction = { readonly kind: "save" | "remove" | "input"; readonly message: string };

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
          error instanceof SendStoppedError
            ? stoppedWriteNote(`the Legion daemon of ${variables.project}`, "saved", {
                method: "PUT",
                stopped: error,
              })
            : apiErrorMessage(error, `Couldn't save ${variables.project}'s Legion daemon.`),
      });
    },
    onMutate: (variables) => {
      const key = daemonKey(variables.project);
      void queryClient.cancelQueries({ exact: true, queryKey: key });
      const previous = queryClient.getQueryData(key);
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
          error instanceof SendStoppedError
            ? stoppedWriteNote(`the removal of ${named}'s Legion daemon`, "made", {
                method: "DELETE",
                stopped: error,
              })
            : apiErrorMessage(error, `Couldn't remove ${named}'s Legion daemon.`),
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

      {legion.isPending ? (
        <p className={`mt-6 ${textMutedOnCanvas}`}>Loading Legion daemons…</p>
      ) : null}
      {legion.replaced ? (
        <div className="mt-6">
          <QueryError
            message="Couldn't load the Legion daemons."
            onRetry={legion.retry}
            {...retryOver(legion.reads)}
          />
        </div>
      ) : null}
      {legion.daemons !== undefined && legion.projects !== undefined ? (
        <>
          <RefreshFailed className="mt-6" reads={legion.reads} what="the Legion daemons" />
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
                  <span data-legion-daemons-empty>No project names a Legion daemon yet.</span>
                </TableEmpty>
              ) : (
                legion.daemons.map((setting) => (
                  <TableRow data-legion-daemon={setting.project} key={setting.project}>
                    <TableCell mono tone="primary">
                      {setting.project}
                    </TableCell>
                    <TableCell data-legion-daemon-url mono tone="secondary">
                      {setting.state_url}
                    </TableCell>
                    <TableCell tone="secondary">
                      <Timestamp at={setting.updated_at} className={textMutedOnSurface} />
                    </TableCell>
                    {human ? (
                      <TableCell align="right">
                        <button
                          aria-label={`Remove the Legion daemon of ${setting.project}`}
                          className={`font-medium refused:cursor-not-allowed refused:opacity-50 ${dangerText} ${dangerHoverText}`}
                          {...heldPress(writing, () => removeDaemon.mutate(setting.project))}
                          type="button"
                        >
                          Remove
                        </button>
                      </TableCell>
                    ) : null}
                  </TableRow>
                ))
              )}
            </TableBody>
          </TableShell>

          {human ? (
            <form
              className={`mt-6 grid gap-4 rounded-xl border p-4 sm:grid-cols-[1fr_1fr_auto] sm:items-end ${borderDefault}`}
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
              <label className={settingsFieldLabel} htmlFor="legion-state-url">
                Legion daemon state URL
                <input
                  {...heldField(writing)}
                  className={settingsMonoInput}
                  id="legion-state-url"
                  onChange={(event) => setStateUrl(event.target.value)}
                  placeholder="https://daemon.example"
                  required
                  title={stateUrl === "" ? undefined : stateUrl}
                  value={stateUrl}
                />
              </label>
              <button
                {...heldOrDisabled(writing, false)}
                className={settingsSubmitButton}
                type="submit"
              >
                Save Legion daemon
              </button>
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
      ) : null}
    </section>
  );
}
