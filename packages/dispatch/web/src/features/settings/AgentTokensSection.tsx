import { DISPATCH_TOKEN_SCOPES } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";

import { api, apiErrorMessage } from "../../api/client";
import { projectsQuery, whoAmIDetailsQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { AgentToken, CreatedAgentToken, DispatchTokenScope } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { ScrollingText } from "../../components/ScrollingText";
import {
  TableBody,
  TableCell,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../components/TableShell";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { compareTimestamps } from "../../lib/timestamps";
import {
  checkboxAccent,
  dangerHoverText,
  successText,
  textMutedOnCanvas,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  inputClasses,
  primaryButtonBg,
  primaryButtonHoverBg,
  secondaryButtonCompact,
  surfaceMutedBg,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useDispatchSignIn } from "../credentials/logic/capabilities";
import { Timestamp } from "../refs/Timestamp";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { settingsSubmitButton } from "./classes";
import {
  ACT_AS_YOU,
  APPROVE,
  type DispatchScopeChoice,
  READ_ONLY,
  SET_P0,
} from "./dispatch-scope-choices";

const agentTokensQueryKey = ["agent-tokens"] as const;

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

/** The scopes a token that writes can hold, in the order a row shows them. The ids are the
 *  writable subset of `DISPATCH_TOKEN_SCOPES`, so a row cannot offer a scope the server does not
 *  mint, and a row offers no Read only: no token that writes becomes read only (the server refuses
 *  it, 400 TOKEN_SCOPES_INPUT), since a person makes a new token for that. */
type WritingTokenScope = Exclude<DispatchTokenScope, "read">;
const WRITING_TOKEN_SCOPES: readonly WritingTokenScope[] = DISPATCH_TOKEN_SCOPES.filter(
  (scope): scope is WritingTokenScope => scope !== "read"
);
const WRITING_SCOPES: readonly DispatchScopeChoice<WritingTokenScope>[] = [
  ACT_AS_YOU,
  APPROVE,
  SET_P0,
];
/** Every word the mint form offers, in the order it shows them (`DISPATCH_TOKEN_SCOPES`). */
const MINT_SCOPES: readonly DispatchScopeChoice<DispatchTokenScope>[] = [
  ACT_AS_YOU,
  APPROVE,
  SET_P0,
  READ_ONLY,
];

/** `offered` without Set P0: what a row and the mint form offer until Dispatch says the person at
 *  the browser holds `p0` (`offersP0` in `AgentTokensSection`). A build before p0 knows no such
 *  word, and a credential gives no scope it does not hold itself, so a box drawn before then would
 *  be a refusal waiting to happen. */
function withoutSetP0<Id extends DispatchTokenScope>(
  offered: readonly DispatchScopeChoice<Id>[]
): readonly DispatchScopeChoice<Id>[] {
  return offered.filter(({ id }) => id !== "p0");
}

const WRITING_SCOPES_WITHOUT_P0 = withoutSetP0(WRITING_SCOPES);

const MINT_SCOPES_WITHOUT_P0 = withoutSetP0(MINT_SCOPES);

/** What the mint form starts and resets to, matching Dispatch's current default mint:
 *  `person` and `approve`, independent of the scopes a writing token can hold. */
const NEW_TOKEN_SCOPES: readonly DispatchTokenScope[] = ["person", "approve"];

/** The words a token holds, `p0` and `read` among them. The route table carries them as plain
 *  strings; `DISPATCH_TOKEN_SCOPES` is the closed list each is one of, so a word this build does
 *  not know is left out rather than drawn as a box nobody can clear, and a token whose list came
 *  back absent holds none. A lost mint is replaced by a token holding this set, so a read-only
 *  token's replacement is read only too. */
function heldScopes(scopes: readonly string[] | null): DispatchTokenScope[] {
  return DISPATCH_TOKEN_SCOPES.filter((known) => scopes?.includes(known) ?? false);
}

/** The whole set after one box is ticked or cleared: the words `offered` draws, in its order, and
 *  after them each word of `held` it does not draw, kept as it is. A row draws Set P0 only once
 *  Dispatch says the person at the browser holds `p0`, so a change made on a row before then
 *  still sends the `p0` its token holds, and no change drops it in silence. No token holds
 *  `approve` without `person`, so ticking Approve ticks Act as you and clearing Act as you clears
 *  Approve, and leaves Set P0, which needs no other scope; and no token holds `read` beside
 *  `approve` or `p0`, since approving and setting P0 are writes, so ticking Read only clears both
 *  and ticking either clears Read only. The server refuses every such pair (400
 *  TOKEN_SCOPES_INPUT), and a form that offered one would be a refusal waiting to happen. No box
 *  is ever disabled for these rules: each press is taken, and the other boxes follow it. */
function scopesAfterChoice<Id extends DispatchTokenScope>(
  offered: readonly DispatchScopeChoice<Id>[],
  held: readonly Id[],
  scope: Id,
  ticked: boolean
): Id[] {
  const next = new Set<DispatchTokenScope>(held);
  if (ticked) {
    next.add(scope);
    if (scope === "approve") {
      next.add("person");
      next.delete("read");
    }
    if (scope === "p0") next.delete("read");
    if (scope === "read") {
      next.delete("approve");
      next.delete("p0");
    }
  } else {
    next.delete(scope);
    if (scope === "person") next.delete("approve");
  }
  const drawn = offered.filter((each) => next.has(each.id)).map((each) => each.id);
  const kept = held.filter((each) => next.has(each) && !offered.some(({ id }) => id === each));
  return [...drawn, ...kept];
}

/** The scope boxes `offered`, for a token's row and for the mint form. `subject` is the token
 *  they belong to, so the boxes of one row are told from another row's by name. `disabled` is for
 *  boxes that cannot apply now: a revoked token's, or the mint form's while its mint is out.
 *  `held` is for a row's boxes while a scope change is out: `aria-disabled`, never disabled, so
 *  the box the reader pressed keeps the focus, and a change of any of them then sends nothing. A
 *  held box is dimmed, as the browser paints a disabled one; a box already disabled keeps the
 *  browser's own look alone, so a revoked token's boxes do not change while another row's change
 *  is out. */
function TokenScopeChoices<Id extends DispatchTokenScope>({
  chosen,
  disabled,
  held = false,
  offered,
  onChoose,
  subject,
}: {
  chosen: readonly Id[];
  disabled: boolean;
  held?: boolean;
  offered: readonly DispatchScopeChoice<Id>[];
  onChoose: (scopes: Id[]) => void;
  subject: string;
}): ReactNode {
  return (
    <div className="space-y-2">
      {offered.map((scope) => (
        <div key={scope.id}>
          <label
            className={`flex items-center gap-2 text-sm font-medium ${textSecondaryOnSurface}`}
          >
            <input
              aria-disabled={held || undefined}
              aria-label={`${scope.label} (${subject})`}
              checked={chosen.includes(scope.id)}
              className={`size-4 shrink-0 rounded ${checkboxAccent}${disabled ? "" : " aria-disabled:opacity-50"}`}
              disabled={disabled}
              onChange={(event) => {
                // Held, a change writes nothing, and the box, controlled, shows the set as it was.
                if (held) return;
                onChoose(scopesAfterChoice(offered, chosen, scope.id, event.target.checked));
              }}
              type="checkbox"
            />
            {scope.label}
          </label>
          <p className={`mt-0.5 max-w-xs text-xs ${textMutedOnSurface}`}>{scope.allows}</p>
        </div>
      ))}
    </div>
  );
}

/** A read-only token's scopes, shown as words with no box: no token changes to or from read
 *  only, and a read-only token's scopes never change, so a person makes a new token instead. */
function ReadOnlyScopes({
  held,
  subject,
}: {
  held: readonly DispatchTokenScope[];
  subject: string;
}): ReactNode {
  return (
    <ul aria-label={`What ${subject} may do`} className="space-y-1">
      {MINT_SCOPES.filter((scope) => held.includes(scope.id)).map((scope) => (
        <li className={`text-sm font-medium ${textSecondaryOnSurface}`} key={scope.id}>
          {scope.label}
        </li>
      ))}
    </ul>
  );
}

/** Selects projects from the existing project list. The caller decides when to save the draft. */
function TokenProjectPicker({
  disabled,
  options,
  selected,
  subject,
  onChange,
}: {
  disabled: boolean;
  options: readonly string[];
  selected: readonly string[];
  subject: string;
  onChange: (projects: string[]) => void;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <MultiSelect
      disabled={disabled}
      emptyMessage="No visible project matches."
      label="Projects"
      onChange={onChange}
      onOpenChange={setOpen}
      open={open}
      options={options}
      searchLabel="Search projects"
      selected={selected}
      triggerAriaLabel={`Projects for ${subject} (${selected.length} selected)`}
    />
  );
}

/** Displays the current list, then the editor for replacing it. */
function TokenProjects({
  disabled,
  options,
  onSave,
  token,
}: {
  disabled: boolean;
  options: readonly string[];
  onSave: (projects: string[]) => void;
  token: AgentToken;
}): ReactNode {
  const [draft, setDraft] = useState<string[]>();
  const projects = token.projects ?? [];
  return (
    <div className={`min-w-36 space-y-2 [overflow-wrap:anywhere] ${textSecondaryOnSurface}`}>
      <p>
        {projects.length > 0
          ? projects.join(", ")
          : token.projects_hidden
            ? "None visible"
            : "None listed"}
      </p>
      {token.projects_hidden ? <p className="text-xs">Some listed projects are hidden.</p> : null}
      {token.revoked_at !== null ? null : draft === undefined ? (
        <button
          aria-label={`Edit projects for ${token.name}`}
          className={secondaryButtonCompact}
          disabled={disabled}
          onClick={() => setDraft([...projects])}
          type="button"
        >
          Edit projects
        </button>
      ) : (
        <>
          <TokenProjectPicker
            disabled={disabled}
            options={options}
            selected={draft}
            subject={token.name}
            onChange={setDraft}
          />
          {token.projects_hidden ? (
            <p className="text-xs">
              Saving replaces the whole list and removes the hidden projects.
            </p>
          ) : null}
          <div className="flex flex-wrap gap-2">
            <button
              className={secondaryButtonCompact}
              disabled={disabled}
              onClick={() => {
                onSave(draft);
                setDraft(undefined);
              }}
              type="button"
            >
              Save projects
            </button>
            <button
              className={secondaryButtonCompact}
              onClick={() => setDraft(undefined)}
              type="button"
            >
              Cancel
            </button>
          </div>
        </>
      )}
    </div>
  );
}

export function AgentTokensSection(): ReactNode {
  const queryClient = useQueryClient();
  // The sign-in guidance shows only where the deployment serves Dispatch sign-ins.
  const signInServed = useDispatchSignIn();
  const [name, setName] = useState("");
  /** What the mint form's boxes hold: Act as you and Approve until the reader changes them. */
  const [newScopes, setNewScopes] = useState<readonly DispatchTokenScope[]>(NEW_TOKEN_SCOPES);
  const [newProjects, setNewProjects] = useState<string[]>([]);
  const [shownToken, setShownToken] = useState<CreatedAgentToken>();
  /** When the token list was last read again after a mint whose answer was lost. */
  const [rereadAt, setRereadAt] = useState<number | undefined>(undefined);
  const { copy, reset: resetCopyStatus, status: copyStatus } = useCopyFeedback();
  const tokens = useQuery({ queryKey: agentTokensQueryKey, queryFn: () => api.listAgentTokens() });
  const projects = useQuery(projectsQuery());
  const projectKeys = projects.data?.map(({ key }) => key) ?? [];
  // The scopes Dispatch says the person at this browser holds (`GET /api/v1/whoami`). Set P0 is
  // drawn, on the mint form and on each row of a token that writes, only once they name `p0`:
  // while the read has not answered, where it failed, and where a build before p0 answered it, no
  // box is drawn and the form mints as it did before p0. A failed read says nothing on the page,
  // since the rest of the section does not need it.
  const caller = useQuery(whoAmIDetailsQuery());
  const offersP0 = caller.isSuccess && caller.data.scopes?.includes("p0") === true;
  const mintScopes = offersP0 ? MINT_SCOPES : MINT_SCOPES_WITHOUT_P0;
  // The form shows a refused mint beside the name it was refused over.
  const createToken = useKeyedWrite({
    inline: true,
    label: (input: {
      name: string;
      before: readonly string[];
      scopes: readonly DispatchTokenScope[];
      projects: string[];
    }) => `New agent token ${input.name}`,
    method: "POST",
    // The whole set the boxes hold, `read` among them for a read-only token.
    write: ({ name: label, scopes, projects }, bounds) =>
      api.createAgentToken(
        { name: label, scopes: [...scopes], ...(projects.length === 0 ? {} : { projects }) },
        bounds
      ),
    onSuccess: (created) => {
      setName("");
      setNewScopes(NEW_TOKEN_SCOPES);
      setNewProjects([]);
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
          token.id === id ? { ...token, revoked_at: new Date().toISOString() } : token
        )
      );
    },
  });
  /** One writing token's boxes, written as the whole set the token is to hold, which never holds
   *  `read`: what its boxes hold, and each word it holds that its row does not draw
   *  (`scopesAfterChoice`). The row reads the set back from the list, so the boxes follow the
   *  write rather than the press. */
  const setTokenScopes = useKeyedWrite({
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
    },
  });
  const setTokenProjects = useKeyedWrite({
    inline: true,
    label: (input: { id: string; name: string; projects: string[] }) =>
      `Projects for agent token ${input.name}`,
    method: "PATCH",
    write: (input, bounds) => api.setAgentTokenProjects(input.id, input.projects, bounds),
    onSuccess: (updated, input) => {
      // Saved with no answer to give: the store reads every query again.
      if (updated === null) return;
      replaceQueryData<AgentToken[]>(queryClient, agentTokensQueryKey, (current = []) =>
        current.map((token) => (token.id === input.id ? updated : token))
      );
    },
  });
  /** Every token the page lists now, read at a press. */
  const listedIds = () => (tokens.data ?? []).map((token) => token.id);
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    // An emptied form - a mint that landed - sends nothing, whatever submits it, and so does one
    // whose mint is out: a held New token is only `aria-disabled`, so its press still submits.
    if (name.trim() === "" || createToken.isPending) return;
    // The boxes the form draws now, and no word it does not: a Set P0 ticked before a later read
    // of whoami named no p0 is no longer drawn, so the reader no longer sees it, and it is not sent.
    const drawn = newScopes.filter((scope) => mintScopes.some(({ id }) => id === scope));
    createToken.mutate({ before: listedIds(), name, projects: newProjects, scopes: drawn });
  };
  /** A mint whose value was lost with its answer, until the next mint or the reader writes
   *  another label: the press's label and listed tokens, and whether the list has been read
   *  again since it landed. */
  const unanswered = createToken.unanswered;
  const lost: LostMint | null =
    unanswered === undefined
      ? null
      : {
          before: unanswered.variables.before,
          label: unanswered.variables.name,
          listed: rereadAt !== undefined && rereadAt >= unanswered.at,
        };
  const candidates = lost === null ? [] : lostTokens(tokens.data, lost);
  /** Revokes `token` - once the reader confirms it, by its label and when it was made - and then
   *  mints another under its label, holding the scopes and projects the lost one held. */
  const replaceLost = (token: AgentToken) => {
    if (token.projects_hidden) return;
    const made = new Date(token.created_at).toLocaleString();
    if (
      !window.confirm(
        `Revoke “${token.name}”, created ${made}? Agents using it stop working at once, and a new token “${token.name}” is minted in its place.`
      )
    ) {
      return;
    }
    revokeToken.mutate(token.id, {
      onSuccess: () =>
        createToken.mutate({
          before: listedIds(),
          name: token.name,
          projects: token.projects ?? [],
          scopes: heldScopes(token.scopes),
        }),
    });
  };
  const tokenWritePending =
    revokeToken.isPending || setTokenProjects.isPending || setTokenScopes.isPending;
  const replacing = tokenWritePending || createToken.isPending;
  const copyToken = () => {
    if (shownToken === undefined) {
      return;
    }
    copy(shownToken.token);
  };
  const revoke = (token: AgentToken) => {
    if (
      window.confirm(`Revoke ${token.name}? Agents using this token will stop working immediately.`)
    ) {
      revokeToken.mutate(token.id);
    }
  };

  return (
    <section aria-labelledby="agent-tokens-heading">
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="agent-tokens-heading">
        Agent tokens
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        Create a token for an agent you run. Its writes are attributed to you.
      </p>

      {tokens.isPending ? (
        <p className={`mt-6 ${textMutedOnCanvas}`}>Loading agent tokens…</p>
      ) : null}
      {tokens.isError ? (
        <div className="mt-6">
          <QueryError
            message="Couldn't load agent tokens."
            onRetry={() => void tokens.refetch()}
            retrying={tokens.isFetching}
          />
        </div>
      ) : null}
      {tokens.isSuccess ? (
        <TableShell
          className="mt-6"
          // A token not revoked draws its Revoke; a revoked token's scope boxes are disabled.
          holdsControls={tokens.data.some((token) => token.revoked_at === null)}
          label="Agent tokens"
        >
          <TableHead>
            <TableHeadCell>Name</TableHeadCell>
            <TableHeadCell>Token</TableHeadCell>
            <TableHeadCell>Created</TableHeadCell>
            <TableHeadCell>Last used</TableHeadCell>
            <TableHeadCell>What it may do</TableHeadCell>
            <TableHeadCell>Projects</TableHeadCell>
            <TableHeadCell>
              <span className="sr-only">Actions</span>
            </TableHeadCell>
          </TableHead>
          <TableBody>
            {tokens.data.length === 0 ? (
              <TableEmpty colSpan={7}>No agent tokens yet.</TableEmpty>
            ) : (
              tokens.data.map((token) => {
                const tokenScopes = heldScopes(token.scopes);
                return (
                  <TableRow key={token.id}>
                    <TableCell tone="primary" weight="medium">
                      {token.name}
                    </TableCell>
                    <TableCell mono tone="secondary">
                      {`dsp_${token.prefix}…`}
                    </TableCell>
                    <TableCell tone="secondary">
                      <Timestamp at={token.created_at} />
                    </TableCell>
                    <TableCell tone="secondary">
                      {token.last_used_at === null ? (
                        "Never used"
                      ) : (
                        <Timestamp at={token.last_used_at} />
                      )}
                    </TableCell>
                    <TableCell>
                      {tokenScopes.includes("read") ? (
                        <ReadOnlyScopes held={tokenScopes} subject={token.name} />
                      ) : (
                        <TokenScopeChoices
                          chosen={WRITING_TOKEN_SCOPES.filter((scope) =>
                            tokenScopes.includes(scope)
                          )}
                          disabled={token.revoked_at !== null}
                          held={tokenWritePending}
                          offered={offersP0 ? WRITING_SCOPES : WRITING_SCOPES_WITHOUT_P0}
                          onChoose={(scopes) =>
                            setTokenScopes.mutate({ id: token.id, name: token.name, scopes })
                          }
                          subject={token.name}
                        />
                      )}
                    </TableCell>
                    <TableCell>
                      <TokenProjects
                        disabled={!projects.isSuccess || tokenWritePending}
                        options={projectKeys}
                        onSave={(projects) =>
                          setTokenProjects.mutate({ id: token.id, name: token.name, projects })
                        }
                        token={token}
                      />
                    </TableCell>
                    <TableCell align="right">
                      {token.revoked_at === null ? (
                        <button
                          aria-label={`Revoke ${token.name}`}
                          className={`min-h-11 px-2 font-medium refused:cursor-not-allowed refused:opacity-50 ${dangerText} ${dangerHoverText}`}
                          {...heldPress(tokenWritePending, () => revoke(token))}
                          type="button"
                        >
                          Revoke
                        </button>
                      ) : (
                        <span className={textMutedOnSurface}>Revoked</span>
                      )}
                    </TableCell>
                  </TableRow>
                );
              })
            )}
          </TableBody>
        </TableShell>
      ) : null}

      {setTokenProjects.isError ? (
        <div className="mt-4">
          <QueryError
            message={
              stoppedNote(setTokenProjects, "the token's project list", "saved") ??
              apiErrorMessage(setTokenProjects.error, "Couldn't save the token's projects.")
            }
            onRetry={setTokenProjects.retry}
            retrying={setTokenProjects.isPending}
          />
        </div>
      ) : null}

      {signInServed ? (
        <div className={`mt-6 rounded-xl border p-4 ${borderDefault}`}>
          <h3 className={`text-base font-semibold ${textPrimaryOnCanvas}`}>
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
            Approve the code it prints on <a href="/credentials/machine">Machine login</a>, then
            start each session with <code>AGENT_SECRETS_MACHINE_IDENTITY=device-login</code>.
            Whatever you approve, the session writes in Dispatch and works on Envoy as its own
            session within your projects; {ACT_AS_YOU.label} adds acting as you. To let it make work
            P0 too, setting P0 or moving, clearing or filing work under a P0 issue, run it with{" "}
            <code>--scope person,p0</code> and tick {SET_P0.label} when you approve it. To ask for
            no scope, run it with <code>--scope none</code>.
          </p>
        </div>
      ) : null}

      <form
        className={`mt-6 flex flex-col gap-4 rounded-xl border p-4 ${borderDefault}`}
        onSubmit={submit}
      >
        <div className="flex flex-col gap-3 sm:flex-row sm:items-end">
          <label
            className={`grid flex-1 gap-1 text-sm font-medium ${textSecondaryOnCanvas}`}
            htmlFor="agent-token-name"
          >
            Token label
            <input
              className={`min-h-11 rounded-md px-3 py-2 ${inputClasses(false)} ${textPrimaryOnSurface}`}
              id="agent-token-name"
              onChange={(event) => {
                createToken.forgetUnanswered();
                setName(event.target.value);
              }}
              placeholder="Architect"
              required
              value={name}
            />
          </label>
          <button
            aria-disabled={createToken.isPending || undefined}
            className={settingsSubmitButton}
            type="submit"
          >
            New token
          </button>
        </div>
        <TokenScopeChoices
          chosen={newScopes}
          disabled={createToken.isPending}
          offered={mintScopes}
          onChoose={setNewScopes}
          subject="new token"
        />
        <div>
          <TokenProjectPicker
            disabled={!projects.isSuccess || createToken.isPending}
            options={projectKeys}
            selected={newProjects}
            subject="the token to make"
            onChange={setNewProjects}
          />
          <p className={`mt-1 text-xs ${textSecondaryOnCanvas}`}>
            A token reaches every public project. List a project so that the token still reaches it
            when the project is private.
          </p>
          {projects.isError ? (
            <QueryError
              message="Couldn't load projects."
              onRetry={() => void projects.refetch()}
              retrying={projects.isFetching}
            />
          ) : null}
        </div>
      </form>
      {lost === null ? null : (
        <div className="mt-4 space-y-2">
          <LandedWithoutAnswer what={`Token “${lost.label}”`}>
            Its value is shown only once and was lost with the answer, so revoke it and mint
            another.
          </LandedWithoutAnswer>
          {candidates.some((token) => token.projects_hidden) ? (
            <p className={`text-sm ${textSecondaryOnCanvas}`}>
              Dispatch cannot copy hidden projects to a replacement. Revoke that token in the list
              and create a new one.
            </p>
          ) : null}
          {!lost.listed ? (
            <p className={`text-sm ${textMutedOnCanvas}`} role="status">
              Looking for it…
            </p>
          ) : candidates.length === 0 ? (
            <p className={`text-sm ${textSecondaryOnCanvas}`} role="status">
              No live token “{lost.label}” made since you pressed New token is listed, so none was
              revoked.
            </p>
          ) : candidates.length === 1 ? (
            <button
              className={settingsSubmitButton}
              {...heldPress(replacing || candidates[0]?.projects_hidden === true, () => {
                if (candidates[0] !== undefined) replaceLost(candidates[0]);
              })}
              type="button"
            >
              Revoke it and mint another
            </button>
          ) : (
            <>
              <p className={`text-sm ${textSecondaryOnCanvas}`}>
                {candidates.length} live tokens “{lost.label}” were made since you pressed New
                token. Pick the one to revoke:
              </p>
              <ul className="space-y-2">
                {candidates.map((token) => (
                  <li key={token.id}>
                    <button
                      className={settingsSubmitButton}
                      {...heldPress(replacing || token.projects_hidden === true, () =>
                        replaceLost(token)
                      )}
                      type="button"
                    >
                      Revoke the one created {new Date(token.created_at).toLocaleString()}
                    </button>
                  </li>
                ))}
              </ul>
            </>
          )}
        </div>
      )}
      {createToken.isError ? (
        <div className="mt-4">
          <QueryError
            message={
              stoppedNote(createToken, "the new agent token", "made") ??
              apiErrorMessage(createToken.error, "Couldn't create the agent token.")
            }
            onRetry={createToken.retry}
            retrying={createToken.isPending}
          />
        </div>
      ) : null}
      {shownToken === undefined ? null : (
        <div className={`mt-4 rounded-xl border p-4 ${card}`} role="status">
          <p className={`font-medium ${textPrimaryOnSurface}`}>
            Copy this token now. It will not be shown again.
          </p>
          <div className="mt-3 flex flex-col gap-3 sm:flex-row sm:items-center">
            <code
              className={`break-all rounded-md px-3 py-2 select-text ${surfaceMutedBg} ${textPrimaryOnSurface}`}
            >
              {shownToken.token}
            </code>
            <button
              className={`min-h-11 rounded-md px-4 py-2 font-medium ${primaryButtonBg} ${primaryButtonHoverBg}`}
              onClick={copyToken}
              type="button"
            >
              Copy token
            </button>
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
    </section>
  );
}

/** A new token's settings to copy, as code: a line of it can run past a narrow screen, and the
 *  block then scrolls sideways (`ScrollingText`). */
const COPY_BLOCK = `mt-2 overflow-x-auto rounded-md p-3 text-sm ${surfaceMutedBg} ${textPrimaryOnSurface}`;
