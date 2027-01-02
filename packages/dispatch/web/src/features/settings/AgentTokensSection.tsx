import type { DispatchTokenScope } from "@legion/contracts";
import type { AgentToken, CreatedAgentToken } from "@legion/contracts/dispatch-api-v2";
import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";
import { ApiError, api } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { meQuery, projectsQuery } from "../../api/queries";
import { replaceQueryData, signedInLogin } from "../../api/query-client";
import { heldPress } from "../../components/held-press";
import { useRelativeTimeTick } from "../../components/list/age";
import { PageError } from "../../components/PageError";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { ScrollingText } from "../../components/ScrollingText";
import { readOut } from "../../hooks/read-button";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { ACT_AS_YOU, SET_P0 } from "../../lib/dispatch-scope-choices";
import { compareTimestamps } from "../../lib/timestamps";
import {
  focusWithinRing,
  successText,
  textMutedOnCanvas,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  surfaceMutedBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useDispatchSignIn } from "../credentials/logic/capabilities";
import { doubtedNote, writeFailure } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { refusedNote, useDrawn, useKeyedWrite } from "../writes/useKeyedWrite";
import { EditTokenDialog, NewTokenDialog, type NewTokenInput } from "./AgentTokenDialogs";
import { isLive, type TokenActions, TokenList } from "./AgentTokenList";
import {
  heldScopes,
  MINT_SCOPES,
  offeredScopes,
  WRITING_SCOPES,
  type WritingTokenScope,
} from "./agent-token-scopes";

const agentTokensQueryKey = ["agent-tokens"] as const;

const CALLER_UNREAD = "Could not check which projects the new token needs.";

/** A mint Dispatch made and lost the answer to: the label it was pressed with, the tokens already
 *  listed under any label when it was pressed (`before`), and whether the token list has been read
 *  again since. */
interface LostMint {
  readonly label: string;
  readonly before: readonly string[];
  readonly listed: boolean;
}

/** The live tokens labelled `label` that were not listed at the press, newest first: the tokens
 *  the lost mint can be. Read by id rather than by time, since the browser's clock and the
 *  database's need not agree. */
function lostTokens(
  tokens: readonly AgentToken[] | undefined,
  { before, label }: LostMint
): AgentToken[] {
  return (tokens ?? [])
    .filter(
      (token) => token.name === label && token.revoked_at === null && !before.includes(token.id)
    )
    .sort((a, b) => compareTimestamps(b.created_at, a.created_at));
}

/**
 * Settings, "Agent tokens". Its groups, in this order:
 *
 * 1. The heading and its sentence, with the primary New token at the right, which opens the New
 *    token dialog (`NewTokenDialog`).
 * 2. A new token's value, shown once, which takes the focus as it is drawn: above the list, as
 *    GitHub shows a new token at the top of its own, so it stands in view once the New token
 *    dialog closes however many tokens are listed.
 * 3. The tokens (`TokenList`): a table of one line per token where the column holds the table
 *    these tokens need with a 40-character name whole, as the reader's browser measures it, and
 *    a card of three lines per token where it does not.
 * 4. Where the deployment serves Dispatch sign-ins, the box that tells a session or tool to use
 *    one.
 * 5. A mint whose answer was lost, with the offer to replace the token it made, and a refused
 *    mint while its dialog is closed.
 *
 * A token's Edit, and a tap on its name on a card, opens its dialog (`EditTokenDialog`), where
 * its scopes change.
 */
export function AgentTokensSection(): ReactNode {
  const queryClient = useQueryClient();
  // The sign-in guidance shows only where the deployment serves Dispatch sign-ins.
  const signInServed = useDispatchSignIn();
  /** Whether the New token dialog is open. */
  const [newTokenOpen, setNewTokenOpen] = useState(false);
  /** The id of the token whose dialog is open. */
  const [editing, setEditing] = useState<string>();
  const editOpener = useRef<HTMLElement>(null);
  const section = useRef<HTMLElement>(null);
  const newTokenButton = useRef<HTMLButtonElement>(null);
  const [shownToken, setShownToken] = useState<CreatedAgentToken>();
  /** The first line of the panel that shows a new token's value. */
  const shownHeading = useRef<HTMLHeadingElement>(null);
  // A new token's value takes the focus as it is drawn, so the page shows its panel, at the top
  // of the section, wherever the reader had scrolled. The New token dialog closes in the commit
  // that draws the value, and gives the focus back to New token in its passive cleanup
  // (`useDialog`); React runs every cleanup of a commit before any of its effects, so this
  // effect's focus lands after that one. A mint from a lost mint's offer opens no dialog, and its
  // value takes the focus all the same. The panel draws the focus as a ring round itself while the
  // focus is anywhere inside it: its first line draws none of its own, and a script's focus
  // matches no `:focus-visible` after a press of Create token with the pointer.
  useEffect(() => {
    if (shownToken !== undefined) shownHeading.current?.focus();
  }, [shownToken]);
  /** When the token list was last read again after a mint whose answer was lost. */
  const [rereadAt, setRereadAt] = useState<number | undefined>(undefined);
  const [replacement, setReplacement] = useState<{
    lost: LostMint;
    candidates: readonly AgentToken[];
  } | null>(null);
  const [replaced, setReplaced] = useState<string>();
  const drawn = useDrawn(true);
  const { copy, reset: resetCopyStatus, status: copyStatus } = useCopyFeedback();
  // A token passes its expiry while the page is open: the list reads the clock on the tick every
  // relative time follows, so the token moves under the ended tokens within it.
  useRelativeTimeTick();
  const now = Date.now();
  const tokens = useQuery({ queryKey: agentTokensQueryKey, queryFn: () => api.listAgentTokens() });
  const tokensRead = usePageRead(agentTokensQueryKey, tokens);
  const me = useQuery(meQuery());
  const rights = usePageRead(meQuery().queryKey, me);
  const caller = rights.replaced ? undefined : me.data;
  const projects = useQuery(projectsQuery());
  const projectsRead = usePageRead(projectsQuery().queryKey, projects);
  const projectKeys = projects.data?.map(({ key }) => key);
  const limited = me.data?.member_kind === "restricted";
  const callerScopes = me.data?.scopes ?? undefined;
  const mintScopes = offeredScopes(MINT_SCOPES, callerScopes).filter(
    ({ id }) => !limited || id !== "read"
  );
  const writingScopes = offeredScopes(WRITING_SCOPES, callerScopes);
  // The New token dialog shows a refused mint beside the label it was refused over.
  const createToken = useKeyedWrite({
    inline: true,
    label: (input: {
      name: string;
      before: readonly string[];
      expiresAt: string;
      projects: readonly string[];
      scopes: readonly DispatchTokenScope[];
    }) => `New agent token ${input.name}`,
    method: "POST",
    // The whole set the boxes hold, `read` among them for a read-only token, and the expiry.
    write: ({ expiresAt, name: label, projects, scopes }, bounds) =>
      api.createAgentToken(
        {
          expires_at: expiresAt,
          name: label,
          scopes: [...scopes],
          ...(projects.length === 0 ? {} : { projects: [...projects] }),
        },
        bounds
      ),
    onSuccess: (created) => {
      setNewTokenOpen(false);
      if (created === null) {
        // Minted, and its value - shown once only - is gone with the answer
        // (`createToken.unanswered`): the token is listed once the list is read again, and the
        // reader can replace it.
        setShownToken(undefined);
        void queryClient
          .invalidateQueries({ queryKey: agentTokensQueryKey })
          .then(() => setRereadAt(Date.now()));
        return;
      }
      const { token, ...safeToken } = created;
      // Each write's answer goes over any read of the list still out, which was asked before the
      // write and would put back the list without it (`replaceQueryData`).
      replaceQueryData<AgentToken[]>(queryClient, agentTokensQueryKey, (current = []) => [
        safeToken,
        ...current,
      ]);
      setShownToken(created);
      resetCopyStatus();
    },
  });
  const revokeToken = useKeyedWrite({
    label: (id: string) => `Agent token ${id} revoked`,
    method: "DELETE",
    write: (id: string, bounds) => api.revokeAgentToken(id, bounds),
    onSuccess: (_result, id) => {
      replaceQueryData<AgentToken[]>(queryClient, agentTokensQueryKey, (current = []) =>
        current.map((token) =>
          token.id === id
            ? { ...token, revoked_at: new Date().toISOString(), revoked_by: null }
            : token
        )
      );
      void queryClient.invalidateQueries(
        { queryKey: agentTokensQueryKey },
        { cancelRefetch: false }
      );
    },
  });
  /** One writing token's scopes, written as the whole set the token is to hold, which never holds
   *  `read`: what its Edit dialog's boxes hold, and each word it holds that the dialog does not
   *  draw (`scopesAfterChoice`). The list reads the set back from the answer, so its labels follow
   *  the write rather than the press. The Edit dialog shows a refused change itself. */
  const setTokenScopes = useKeyedWrite({
    inline: true,
    label: (input: { id: string; name: string; scopes: WritingTokenScope[] }) =>
      `What agent token ${input.name} may do`,
    method: "PATCH",
    write: (input, bounds) => api.setAgentTokenScopes(input.id, input.scopes, bounds),
    onSuccess: (updated, input) => {
      replaceQueryData<AgentToken[]>(queryClient, agentTokensQueryKey, (current = []) =>
        current.map((token) =>
          token.id === input.id ? (updated ?? { ...token, scopes: input.scopes }) : token
        )
      );
      setEditing((open) => (open === input.id ? undefined : open));
    },
  });
  /** Every token the page lists now, read at a press. */
  const listedIds = () => (tokens.data ?? []).map((token) => token.id);
  const mint = ({ expiresAt, name, projects, scopes }: NewTokenInput) => {
    if (caller === undefined || (limited && projects.length === 0)) return;
    createToken.mutate({
      before: listedIds(),
      expiresAt: expiresAt.toISOString(),
      name,
      projects: scopes.includes("read") ? [] : projects,
      scopes,
    });
  };
  /** A mint whose value was lost with its answer, until the next mint or the reader writes
   *  another label: the press's label and listed tokens, and whether the list has been read
   *  again since it landed. */
  const unanswered = createToken.unanswered;
  const activeRecovery = useRef<typeof unanswered>(undefined);
  useLayoutEffect(() => {
    activeRecovery.current = unanswered;
    return () => {
      activeRecovery.current = undefined;
    };
  }, [unanswered]);
  const lost =
    replacement?.lost ??
    (unanswered === undefined
      ? null
      : {
          before: unanswered.variables.before,
          label: unanswered.variables.name,
          listed: rereadAt !== undefined && rereadAt >= unanswered.at,
        });
  const candidates =
    replacement?.candidates ?? (lost === null ? [] : lostTokens(tokens.data, lost));
  const needsProjectRead = candidates.some((token) => (token.projects?.length ?? 0) > 0);
  const checkingReplacement =
    needsProjectRead && (projects.data === undefined || projectsRead.replaced);
  const projectsUnchecked = needsProjectRead && projectsRead.error !== undefined;
  const replaceable = candidates.filter((token) => {
    const names = token.projects ?? [];
    return (
      (!limited || names.length > 0) && names.every((name) => projectKeys?.includes(name) === true)
    );
  });
  /** Revokes `token` - once the reader confirms it, by its label and when it was made - and then
   *  mints another under its label, holding the scopes the lost one held, to the same expiry. */
  const replaceLost = async (token: AgentToken) => {
    const login = signedInLogin(queryClient);
    if (login === undefined || unanswered === undefined || lost === null) return;
    const made = new Date(token.created_at).toLocaleString();
    if (
      !window.confirm(
        `Revoke “${token.name}”, created ${made}? Agents using it stop working at once, and a new token “${token.name}” is minted in its place.`
      )
    ) {
      return;
    }
    const names = token.projects ?? [];
    if (names.length > 0) {
      const projectsNow = queryClient.getQueryState(projectsQuery().queryKey);
      if (projectsNow !== undefined && readOut(projectsNow)) return;
      try {
        const current = await queryClient.fetchQuery({ ...projectsQuery(), staleTime: 0 });
        if (!names.every((name) => current.some(({ key }) => key === name))) return;
      } catch {
        return;
      }
    }
    if (activeRecovery.current !== unanswered || signedInLogin(queryClient) !== login) return;
    setReplacement({ candidates, lost });
    try {
      await revokeToken.mutateAsync(token.id);
      if (!drawn.current || signedInLogin(queryClient) !== login) return;
      await createToken.mutateAsync({
        before: listedIds(),
        expiresAt: token.expires_at,
        name: token.name,
        projects: names,
        scopes: heldScopes(token.scopes),
      });
    } catch {
      // The hooks show their own refusals.
    } finally {
      setReplacement(null);
    }
  };
  const replacing =
    replacement !== null ||
    revokeToken.isPending ||
    createToken.isPending ||
    me.isPending ||
    (needsProjectRead && readOut(projects));
  const replaceRefused = rights.replaced ? CALLER_UNREAD : undefined;
  const pressReplace = (token: AgentToken) => {
    setReplaced(token.id);
    void replaceLost(token).finally(() => setReplaced(undefined));
  };
  const beingReplaced = replacing ? replaced : undefined;
  const copyToken = () => {
    if (shownToken === undefined) {
      return;
    }
    copy(shownToken.token);
  };
  const actions: TokenActions = {
    edit: (token, opener) => {
      editOpener.current = opener;
      // An Edit dialog opens on no refusal of an earlier one; a change still out stays out, and
      // holds this dialog's Save and boxes until it is answered, as one change at a time is made.
      if (!setTokenScopes.isPending) setTokenScopes.reset();
      setEditing(token.id);
    },
    revoke: (token) => {
      if (
        window.confirm(
          `Revoke ${token.name}? Agents using this token will stop working immediately.`
        )
      ) {
        revokeToken.mutate(token.id);
      }
    },
    held: revokeToken.isPending,
    revoking: revokeToken.isPending && replacement === null ? revokeToken.variables : undefined,
  };
  if (tokensRead.replaced && editing !== undefined) setEditing(undefined);
  const edited = tokens.data?.find((token) => token.id === editing);
  const editFocusReturn = (id: string): HTMLElement | undefined => {
    if (editOpener.current?.isConnected) return undefined;
    return (
      section.current?.querySelector<HTMLElement>(`[data-edit-token="${CSS.escape(id)}"]`) ??
      newTokenButton.current ??
      undefined
    );
  };
  const scopesFailure =
    edited === undefined || !setTokenScopes.isError || setTokenScopes.variables?.id !== edited.id
      ? undefined
      : writeFailure(
          setTokenScopes,
          `the scopes of ${edited.name}`,
          "changed",
          refusedNote(`change what ${edited.name} may do`, setTokenScopes.error)
        );
  const callerRefusal = rights.replaced
    ? {
        error: me.error,
        message: CALLER_UNREAD,
        onRetry: () => void me.refetch(),
        reads: [me],
      }
    : undefined;
  const mintError = createToken.error instanceof ApiError ? createToken.error : null;
  const projectRefusalMessage =
    mintError?.code === "PROJECTS_REQUIRED"
      ? "Choose at least one project for this token."
      : mintError?.code === "TOKEN_PROJECTS_INPUT"
        ? mintError.message
        : undefined;
  const mintFailure = writeFailure(
    createToken,
    "the new agent token",
    "made",
    "Couldn't create the agent token.",
    projectRefusalMessage
  );
  const mintRefusal = (retryable: boolean) => {
    if (!createToken.isError) return undefined;
    const doubted =
      retryable || projectRefusalMessage !== undefined
        ? undefined
        : doubtedNote(
            createToken.error,
            "the new agent token",
            "made",
            "Create token sends what the form shows now."
          );
    return {
      message: doubted ?? mintFailure.message,
      onRetry: retryable && mintFailure.retryable ? createToken.retry : undefined,
      retrying: createToken.isPending,
    };
  };
  const refusedMint = newTokenOpen ? undefined : mintRefusal(true);

  return (
    <section aria-labelledby="agent-tokens-heading" ref={section}>
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0">
          <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="agent-tokens-heading">
            Agent tokens
          </h2>
          <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
            Create a token for an agent you run. Its writes are attributed to you.
          </p>
        </div>
        <Button onClick={() => setNewTokenOpen(true)} ref={newTokenButton} variant="primary">
          New token
        </Button>
      </div>

      {shownToken === undefined ? null : (
        <div
          className={`mt-6 rounded-lg border p-4 focus-within:ring-2 ${focusWithinRing} ${card}`}
          role="status"
        >
          <h3
            className={`font-medium outline-none ${textPrimaryOnSurface}`}
            ref={shownHeading}
            tabIndex={-1}
          >
            Copy this token now. It will not be shown again.
          </h3>
          <div className="mt-3 flex flex-col gap-3 sm:flex-row sm:items-center">
            <code
              className={`break-all rounded-md px-3 py-2 select-text ${surfaceMutedBg} ${textPrimaryOnSurface}`}
            >
              {shownToken.token}
            </code>
            <Button onClick={copyToken} variant="primary">
              Copy token
            </Button>
          </div>
          {copyStatus === "idle" ? null : (
            <p
              aria-live="polite"
              className={`mt-2 text-sm ${copyStatus === "copied" ? successText : dangerText}`}
            >
              {copyStatus === "copied" ? "Copied" : "Copy failed - select the text"}
            </p>
          )}
          <p className={`mt-4 text-sm ${textSecondaryOnSurface}`}>
            Put this in <code>~/.config/legion/envoy.json</code>:
          </p>
          <ScrollingText className={COPY_BLOCK}>
            <code>
              {JSON.stringify(
                {
                  dispatch: {
                    enabled: true,
                    serverUrl: window.location.origin,
                    token: shownToken.token,
                  },
                },
                null,
                2
              )}
            </code>
          </ScrollingText>
          <p className={`mt-2 text-sm ${textSecondaryOnSurface}`}>
            If the file exists, replace its <code>dispatch</code> section with this one and keep the
            rest. A session under a named omp profile, or with <code>CLAUDE_CONFIG_DIR</code> set,
            reads the <code>envoy.json</code> in that directory instead; any other session reads the
            file <code>ENVOY_CONFIG_FILE</code> names when it is set.
          </p>
          <p className={`mt-4 text-sm ${textSecondaryOnSurface}`}>
            Or set these environment variables:
          </p>
          <ScrollingText className={COPY_BLOCK}>
            <code>{`DISPATCH_URL=${window.location.origin}\nDISPATCH_TOKEN=${shownToken.token}`}</code>
          </ScrollingText>
        </div>
      )}

      {tokensRead.kind === "loading" ? (
        <p className={`mt-6 ${textMutedOnCanvas}`}>Loading agent tokens…</p>
      ) : null}
      {tokensRead.replaced ? (
        <div className="mt-6">
          <PageError message="Couldn't load agent tokens." reads={[tokensRead]} />
        </div>
      ) : null}
      {tokensRead.replaced || tokens.data === undefined ? null : (
        <>
          <RefreshFailed className="mt-6" reads={[tokensRead]} what="the agent tokens" />
          <TokenList
            actions={actions}
            now={now}
            person={caller?.person ?? undefined}
            tokens={tokens.data}
          />
        </>
      )}

      {signInServed ? (
        <div className={`mt-6 rounded-lg border p-4 ${borderDefault}`}>
          <h3 className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>
            Sign in a session or tool
          </h3>
          <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
            A session or tool that needs Dispatch alone can use a Dispatch sign-in instead of a
            personal token. Run this in your own terminal, with the secrets broker's address:
          </p>
          <code className={`mt-2 block text-sm ${textPrimaryOnSurface}`}>
            AGENT_SECRETS_URL=&lt;broker&gt; dispatch login --device --person &lt;you&gt; --scope
            person
          </code>
          <p className={`mt-2 text-sm ${textSecondaryOnCanvas}`}>
            Approve the code it prints on{" "}
            {/* A link inside the sentence keeps its line box below 1280 px rather than taking the
                44 px floor every other link takes there, which broke the sentence. */}
            <a className="dispatch-inline-link" href="/credentials/machine">
              Machine login
            </a>
            , then start each session with <code>AGENT_SECRETS_MACHINE_IDENTITY=device-login</code>.
            Whatever you approve, the session writes in Dispatch and works on Envoy as its own
            session within your projects; {ACT_AS_YOU.label} adds acting as you. To let it make work
            P0 too, setting P0 or moving, clearing or filing work under a P0 issue, run it with{" "}
            <code>--scope person,p0</code> and tick {SET_P0.label} when you approve it. For issue
            creation without acting as you on other routes, run it with{" "}
            <code>--scope issue-create</code>. To ask for no scope, run it with{" "}
            <code>--scope none</code>.
          </p>
        </div>
      ) : null}

      {lost === null ? null : (
        <div className="mt-4 space-y-2">
          <LandedWithoutAnswer what={`Token “${lost.label}”`}>
            Its value is shown only once and was lost with the answer.
          </LandedWithoutAnswer>
          {!lost.listed ? (
            <p className={`text-sm ${textMutedOnCanvas}`} role="status">
              Looking for it…
            </p>
          ) : candidates.length === 0 ? (
            <p className={`text-sm ${textSecondaryOnCanvas}`} role="status">
              No live token “{lost.label}” made since you pressed Create token is listed, so none
              was revoked.
            </p>
          ) : checkingReplacement ? (
            projectsUnchecked ? null : (
              <p role="status">Checking the token's projects…</p>
            )
          ) : replaceable.length === 0 ? (
            <p className={`text-sm ${textSecondaryOnCanvas}`}>
              Select a project and make a new token. Revoke the old token once the new one works.
            </p>
          ) : replaceable.length === 1 && candidates.length === 1 ? (
            <Button
              onClick={
                heldPress(replacing, () => {
                  if (replaceable[0] !== undefined) pressReplace(replaceable[0]);
                }).onClick
              }
              pending={replacing}
              refused={replaceRefused}
              variant="primary"
            >
              {beingReplaced === undefined
                ? "Revoke it and mint another"
                : "Revoking it and minting another…"}
            </Button>
          ) : (
            <>
              <p className={`text-sm ${textSecondaryOnCanvas}`}>
                {replaceable.length === candidates.length
                  ? `${replaceable.length} live tokens “${lost.label}” were made since you pressed Create token. Pick the one to revoke:`
                  : `${replaceable.length} of the live tokens “${lost.label}” can be replaced. Pick the one to revoke:`}
              </p>
              {replaceable.length < candidates.length ? (
                <p className={`text-sm ${textSecondaryOnCanvas}`}>
                  The other tokens list projects you no longer see. Make new tokens for them before
                  revoking them.
                </p>
              ) : null}
              <ul className="space-y-2 xl:any-pointer-coarse:space-y-6">
                {replaceable.map((token) => {
                  const made = new Date(token.created_at).toLocaleString();
                  return (
                    <li
                      className="flex flex-wrap items-center gap-x-2 gap-y-1 xl:any-pointer-coarse:gap-y-2"
                      key={token.id}
                    >
                      <Button
                        aria-label={`${beingReplaced === token.id ? "Revoking" : "Revoke"} the one created ${made}`}
                        onClick={heldPress(replacing, () => pressReplace(token)).onClick}
                        pending={replacing}
                        refused={replaceRefused}
                        variant="primary"
                      >
                        {beingReplaced === token.id
                          ? "Revoking the one created…"
                          : "Revoke the one created"}
                      </Button>
                      <span aria-hidden="true" className={`text-sm ${textPrimaryOnCanvas}`}>
                        {made}
                      </span>
                    </li>
                  );
                })}
              </ul>
            </>
          )}
          {lost.listed && projectsUnchecked ? (
            <QueryError
              message="Could not check the token's projects."
              onRetry={() => void projects.refetch()}
              reads={[projectsRead]}
            />
          ) : null}
          {newTokenOpen || replaceable.length === 0 || callerRefusal === undefined ? null : (
            <QueryError {...callerRefusal} />
          )}
        </div>
      )}
      {/* A refused mint stands in its dialog while the dialog is open, and here once it is not. */}
      {refusedMint === undefined ? null : (
        <div className="mt-4">
          <QueryError {...refusedMint} />
        </div>
      )}

      {newTokenOpen ? (
        <NewTokenDialog
          callerPending={caller === undefined}
          limited={limited}
          minting={createToken.isPending}
          offered={mintScopes}
          onCancel={() => setNewTokenOpen(false)}
          onLabelChange={createToken.forgetUnanswered}
          onMint={mint}
          projectError={projectsRead.replaced}
          projectKeys={projectKeys}
          refusal={(showsWhatWasSent) => callerRefusal ?? mintRefusal(showsWhatWasSent)}
        />
      ) : null}
      {edited === undefined ? null : (
        <EditTokenDialog
          key={edited.id}
          live={isLive(edited, now)}
          now={now}
          offered={writingScopes}
          onCancel={() => setEditing(undefined)}
          onSave={(scopes) => setTokenScopes.mutate({ id: edited.id, name: edited.name, scopes })}
          person={caller?.person ?? undefined}
          refusal={
            scopesFailure === undefined ? null : (
              <QueryError
                message={scopesFailure.message}
                onRetry={scopesFailure.retryable ? setTokenScopes.retry : undefined}
                retrying={setTokenScopes.isPending}
              />
            )
          }
          restoreFocusTo={() => editFocusReturn(edited.id)}
          saving={setTokenScopes.isPending}
          token={edited}
        />
      )}
    </section>
  );
}

/** A new token's settings to copy, as code: a line of it can run past a narrow screen, and the
 *  block then scrolls sideways (`ScrollingText`). */
const COPY_BLOCK = `mt-2 overflow-x-auto rounded-md p-3 text-sm ${surfaceMutedBg} ${textPrimaryOnSurface}`;
