// The Settings page's Legion section: the daemon addresses a person typed, and the projects whose
// daemon Dispatch reads with none.
// Dispatch records each state change a project's daemon publishes without an address: it asks the
// daemon for its whole state over the bus, only where the changes cannot carry the state. An
// address here is an override for a daemon whose release does not answer that request, which
// Dispatch then reads at `GET /legion/v1/state` under it; the daemon's first good snapshot answer
// retires the address, and the route answers a retired address `null`, as it answers none. The
// section lists such a project all the same, as every project Dispatch records with no address:
// its row says Dispatch reads the daemon over the bus, and offers the Remove that forgets it.
// Removing a project's daemon forgets it: everything already recorded stays, its next state
// change makes a read over the bus, its daemon's first good snapshot answer starts the record
// again, and its board answers `404 LEGION_NOT_CONFIGURED` until then; a daemon whose release does
// not answer that request is read no more until an address is named again. No page draws what
// Dispatch records: nothing in the dashboard reads the board it feeds
// (`GET /api/v1/projects/{key}/legion/board`).
//
// No route lists every project's daemon, so the section reads each project's
// `GET /api/v1/projects/{key}/legion/daemon`, and the one cross-project read,
// `GET /api/v2/legion/admission-blocks`, for the projects Dispatch reads a daemon of with no typed
// address (`useLegionDaemons`); a write changes the one entry of the project it names, and a
// Remove takes its project off the cross-project read's list too, while its row keeps its place.
// The two writes are `PUT` and `DELETE /api/v1/projects/{key}/legion/daemon`, classed
// `scopeDeployment` beside a project's default repository and the Delivery settings: pointing
// Dispatch at a host is the deployment's business, not one project's. A credential naming one
// project is refused by the server, which is the only role Dispatch has, so the controls are
// offered to any signed-in person (`useIsHuman`) and the server refuses the rest; its refusal is
// shown under the form as it wrote it.
import type { LegionAdmissionBlocksResponse } from "@legion/contracts/dispatch-api-v2";
import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";

import { api, apiErrorMessage, isLegionDaemonForgotten, removedEvenIfGone } from "../../api/client";
import { legionAdmissionBlocksQuery, legionDaemonQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { LegionSetting } from "../../api/types";
import { heldField, heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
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
import { Timestamp } from "../refs/Timestamp";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { settingsFieldLabel, settingsMonoInput, settingsSubmitButton } from "./classes";
import { NoProjectPicked, ProjectSelect } from "./ProjectSelect";
import { type Removal, useLegionDaemons } from "./useLegionDaemons";

/** A daemon a person named: the project it serves and the base URL its state is read from. */
interface DaemonInput {
  readonly project: string;
  readonly state_url: string;
}

/** A write the server refused or never answered, or a URL the field itself refused, with what
 *  the page says about it: the server's own reason where it gave one, what a write the reader
 *  stopped may have done and what Retry does with it (`retry`), else a generic line. An `input`
 *  refusal is the field's, so no Retry is offered for it - the URL has to change first. */
type FailedAction = { readonly kind: "save" | "remove" | "input"; readonly message: string };

/** What a project's entry held before a write changed it: its daemon, `null` for none, or
 *  `undefined` where the entry was never read. */
type PreviousDaemon = { previous: LegionSetting | null | undefined };

/** What a removal changed before Dispatch answered it: the project's entry (`PreviousDaemon`) and
 *  the cross-project read's list, `undefined` where it was never read. */
type PreviousRemoval = PreviousDaemon & {
  readonly previousRead: LegionAdmissionBlocksResponse | undefined;
};

/** Whether the `404` Dispatch answered a removal of `named`'s daemon with finds it forgotten
 *  (`isLegionDaemonForgotten`): read again, Dispatch no longer lists the project among those it
 *  reads a daemon of. An earlier build answers that `404` for a project it holds no address of,
 *  and forgets nothing, so while a release rolls back a project still listed is not removed. The
 *  removal then fails with the page's own error rather than that `404`, which a removal's write
 *  takes as landed after an attempt it had no answer to (`writeUnderKey`). */
async function forgotten(named: string, error: unknown): Promise<boolean> {
  if (!isLegionDaemonForgotten(error)) return false;
  const { projects } = await api.getLegionAdmissionBlocks();
  if (projects.every((block) => block.project !== named)) return true;
  throw new Error(`Dispatch answered that ${named} has no Legion daemon to forget, and lists it.`);
}

/** The daemon base URL a setting may hold, trimmed, or the refusal that names what is wrong with
 *  it - the server's rule and the server's own words, so the field refuses what it would refuse
 *  and says the same thing (`legionStateURL`,
 *  packages/envoy/internal/dispatch/api/settings_legion.go). A URL the server parses differently
 *  is still its call: its 400 shows where this one would. */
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
    // A URL with no path parses here with `/` for one, since the trailing slash is trimmed above.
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

/** Each project's Legion daemon, one row per project that names one and one per project whose
 *  daemon Dispatch reads with no typed address, and - for a signed-in person - the field that
 *  names one and the Remove that forgets it, after which the project's next state change reads
 *  its daemon again over the bus.
 *
 *  Its form's groups, in this order: Project, Legion daemon state URL and Save Legion daemon,
 *  three columns from `sm` and one below it; each field shrinks with its column, and a URL longer
 *  than its field ends in an ellipsis with the whole URL as its title. */
export function LegionDaemonsSection(): ReactNode {
  const queryClient = useQueryClient();
  const human = useIsHuman();
  const [project, setProject] = useState("");
  // The form was submitted with no project picked, and says so until one is.
  const [projectMissing, setProjectMissing] = useState(false);
  const [stateUrl, setStateUrl] = useState("");
  const [failedAction, setFailedAction] = useState<FailedAction>();
  // Each project a Remove was pressed on, until the page is left. Its row keeps its place, saying
  // the removal is out and then made, its Remove held: a row that left its place would move the
  // next row's Remove under the pointer, and the second press of a slow double-click, which the
  // hold no longer stops once Dispatch has answered the first, would remove that project too.
  const [removals, setRemovals] = useState<ReadonlyMap<string, Removal>>(() => new Map());
  const noteRemoval = (named: string, removal: Removal | undefined) =>
    setRemovals((current) => {
      const next = new Map(current);
      if (removal === undefined) next.delete(named);
      else next.set(named, removal);
      return next;
    });
  const legion = useLegionDaemons(removals);
  const daemonKey = (named: string) => legionDaemonQuery(named).queryKey;
  const readKey = legionAdmissionBlocksQuery().queryKey;
  // Both writes show their refusal under the form, with the row they changed put back. Neither
  // holds back the project's reads while it is out (`holds`): another browser names a project's
  // daemon as this one does, and no live event names it, so a hold would keep that change back
  // until this write's answer, however late. A read already out at the press is given up in the
  // step the press shows its row, so no second press reads the row from before it; one Dispatch
  // answers before it takes the write can still show the old row until the write settles and the
  // project is read again.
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
            ? // Built inside `saveDaemon`'s own `onError`, where its `KeyedWriteResult` is not in
              // hand to read the method from; it is this write's own `PUT` (`useKeyedWrite` method).
              stoppedWriteNote(`the Legion daemon of ${variables.project}`, "saved", {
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
        // As the server keeps it: whoever first named this project's daemon, else this person.
        created_by: previous?.created_by ?? { id: "you", kind: "user" },
        project: variables.project,
        state_url: variables.state_url,
        updated_at: new Date().toISOString(),
      };
      queryClient.setQueryData(key, optimistic);
      return { previous };
    },
    // A landing with no answer keeps the optimistic row; `onSettled` reads the project again. An
    // answer goes over any read of the project still out, asked before it (`replaceQueryData`).
    onSuccess: (setting) => {
      if (setting !== null) {
        replaceQueryData(queryClient, daemonKey(setting.project), setting);
      }
      setFailedAction(undefined);
      setProject("");
      setStateUrl("");
    },
    // The answer is the row as the server saved it when it answered; reading the project again
    // once the write settles leaves the page on the server's state.
    onSettled: (_setting, _error, variables) =>
      queryClient.invalidateQueries({ queryKey: daemonKey(variables.project) }),
  });
  // A removal takes its project off the cross-project read's list in the step of the press too,
  // with its entry, so neither a row with an address nor one read over the bus is drawn from them,
  // and puts both back where Dispatch refused it. A `404` that finds no daemon to forget, with the
  // project gone from the projects Dispatch reads a daemon of (`forgotten`), says another page
  // removed it first, or an earlier try of this removal did and its answer was lost. The project
  // is then as the press asked, so the removal is made, where a refusal's Retry would only get the
  // same answer.
  const removeDaemon = useKeyedWrite<void, string, PreviousRemoval>({
    method: "DELETE",
    write: (named: string, bounds) =>
      removedEvenIfGone(api.deleteLegionDaemon(named, bounds), (error) => forgotten(named, error)),
    inline: true,
    label: (named) => `${named}'s Legion daemon removed`,
    onError: (error, named, context) => {
      noteRemoval(named, undefined);
      queryClient.setQueryData(daemonKey(named), context?.previous);
      queryClient.setQueryData(readKey, context?.previousRead);
      setFailedAction({
        kind: "remove",
        message:
          error instanceof SendStoppedError
            ? // Built inside `removeDaemon`'s own `onError`, where its `KeyedWriteResult` is not in
              // hand to read the method from; it is this write's own `DELETE` (`useKeyedWrite`).
              stoppedWriteNote(`the removal of ${named}'s Legion daemon`, "made", {
                method: "DELETE",
                stopped: error,
              })
            : apiErrorMessage(error, `Couldn't remove ${named}'s Legion daemon.`),
      });
    },
    onMutate: (named) => {
      noteRemoval(named, "out");
      const key = daemonKey(named);
      void queryClient.cancelQueries({ exact: true, queryKey: key });
      void queryClient.cancelQueries({ exact: true, queryKey: readKey });
      const previous = queryClient.getQueryData(key);
      const previousRead = queryClient.getQueryData(readKey);
      queryClient.setQueryData(key, null);
      if (previousRead !== undefined) {
        queryClient.setQueryData(readKey, {
          ...previousRead,
          projects: previousRead.projects.filter((block) => block.project !== named),
        });
      }
      return { previous, previousRead };
    },
    onSuccess: (_answer, named) => {
      noteRemoval(named, "made");
      setFailedAction(undefined);
    },
    onSettled: (_answer, _error, named) =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: daemonKey(named) }),
        queryClient.invalidateQueries({ queryKey: readKey }),
      ]),
  });

  // The refusal on screen is the newest press of its write: a later press of either write that
  // lands lets it go, and Retry waits while either is out. So Retry is that write's own (`retry`),
  // which makes a press the reader stopped again as that press. Both are a `PUT` or a `DELETE`,
  // which sends no key, so that is the same change sent again. The field's own refusal of a URL
  // made no press, and offers no Retry.
  const retry = () => {
    if (failedAction?.kind === "save") {
      saveDaemon.retry();
      return;
    }
    if (failedAction?.kind === "remove") {
      removeDaemon.retry();
    }
  };
  // While either write is out, Save Legion daemon and every row's Remove are held by
  // `aria-disabled` (`heldPress`), and the address box by `aria-disabled` and read-only, never
  // disabled: the control the reader pressed or submitted from keeps the focus, and a press or a
  // submit then sends nothing.
  const writing = saveDaemon.isPending || removeDaemon.isPending;
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (writing) return;
    // The project list is a button, which no `required` holds: an empty one files nothing here.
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
  const rows = legion.rows;

  return (
    <section aria-labelledby="legion-daemons-heading" data-legion-daemons>
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="legion-daemons-heading">
        Legion
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        Dispatch records each state change a project&apos;s Legion daemon publishes, with no address
        here: it asks the daemon for its whole state over the bus. Dispatch reads the daemon&apos;s
        whole state only to start that record or to check what it recorded; it does not poll the
        daemon on a timer. No page shows that record yet. Name an address here only for a daemon
        whose release does not answer that request: Dispatch then reads{" "}
        <code>/legion/v1/state</code> under it, the daemon&apos;s base URL with no path. At the
        daemon&apos;s first good answer the address retires, and its project is listed as read over
        the bus, as is every project Dispatch records with no address. Removing a project&apos;s
        daemon forgets it and any address it has, typed or retired, and what was recorded stays: its
        next state change asks the daemon for its whole state again, and the record starts again at
        the daemon&apos;s first good answer; until then the project&apos;s Legion board answers 404.
        A daemon whose release does not answer is read again only once an address is named here.
        {human ? "" : " Sign in to name one."}
      </p>

      {legion.isPending ? (
        <p className={`mt-6 ${textMutedOnCanvas}`}>Loading Legion daemons…</p>
      ) : null}
      {legion.isError ? (
        <div className="mt-6">
          <QueryError
            message="Couldn't load the Legion daemons."
            onRetry={legion.retry}
            retrying={legion.isFetching}
          />
        </div>
      ) : null}
      {rows !== undefined && legion.projects !== undefined ? (
        <>
          <TableShell
            className="mt-6"
            // Each row draws its Remove, for a person alone.
            holdsControls={human && rows.length > 0}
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
              {rows.length === 0 ? (
                <TableEmpty colSpan={human ? 4 : 3}>
                  <span data-legion-daemons-empty>No project names a Legion daemon yet.</span>
                </TableEmpty>
              ) : (
                rows.map((row) => (
                  <TableRow data-legion-daemon={row.project} key={row.project}>
                    <TableCell mono tone="primary">
                      {row.project}
                    </TableCell>
                    {row.kind === "removed" ? (
                      <TableCell data-legion-daemon-removal={row.removal} tone="secondary">
                        {/* Told to a screen reader as it changes: the press moves no focus here. */}
                        <span role="status">{row.removal === "out" ? "Removing…" : "Removed"}</span>
                      </TableCell>
                    ) : row.kind === "bus" ? (
                      // A daemon Dispatch reads over the bus, with no typed address. What its
                      // Remove does is the section's paragraph's to say: a control carries no help
                      // text (packages/dispatch/AGENTS.md).
                      <TableCell data-legion-daemon-bus tone="secondary">
                        Read over the bus
                      </TableCell>
                    ) : (
                      <TableCell data-legion-daemon-url mono tone="secondary">
                        {row.setting.state_url}
                      </TableCell>
                    )}
                    <TableCell tone="secondary">
                      {row.kind === "address" ? (
                        <Timestamp at={row.setting.updated_at} className={textMutedOnSurface} />
                      ) : null}
                    </TableCell>
                    {human ? (
                      <TableCell align="right">
                        <button
                          aria-label={`Remove the Legion daemon of ${row.project}`}
                          className={`font-medium refused:cursor-not-allowed refused:opacity-50 ${dangerText} ${dangerHoverText}`}
                          {...heldPress(writing || row.kind === "removed", () =>
                            removeDaemon.mutate(row.project)
                          )}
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
                aria-disabled={writing || undefined}
                className={settingsSubmitButton}
                type="submit"
              >
                Save Legion daemon
              </button>
            </form>
          ) : null}
          {projectMissing ? <NoProjectPicked /> : null}
        </>
      ) : null}
      {/* Drawn whether or not the daemons could be read: a removal the reader stopped while
          Dispatch was down still says what it may have done. */}
      {failedAction !== undefined ? (
        <div className="mt-4">
          <QueryError
            message={failedAction.message}
            onRetry={failedAction.kind === "input" ? undefined : retry}
            retrying={writing}
          />
        </div>
      ) : null}
    </section>
  );
}
