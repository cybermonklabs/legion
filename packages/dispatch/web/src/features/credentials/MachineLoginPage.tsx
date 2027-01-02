import type { RecordResponse } from "@legion/contracts";
import { signInScopes } from "@legion/contracts/dispatch-api-constants";
import { Button, Field, Input } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useId, useState } from "react";
import {
  api,
  apiErrorMessage,
  type CredentialApproval,
  credentialApprovalRequest,
  credentialDenialRequest,
} from "../../api/client";
import { armHeldClick, refusedFor } from "../../components/held-press";
import { PageTitle } from "../../components/PageHeader";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  BOX_SIGN_IN_APPROVE,
  signInScopeStartsTicked,
  signInScopesText,
} from "../../lib/dispatch-scope-choices";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, pressClearance, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { doubtedNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { CredentialDecisionButtons } from "./CredentialDecisionButtons";
import { CredentialRecordFacts } from "./CredentialRecordFacts";
import { machineLoginsQuery, machineName } from "./logic/machineLogins";
import { signInsQuery } from "./logic/signins";
import { MachineLoginsSection } from "./MachineLoginsSection";

function MachineLoginDecision({
  credentialId,
  event,
  host,
  reason,
  service,
  signIn,
}: {
  credentialId: string | null;
  event: string;
  host: string;
  reason: string;
  service: string | null;
  signIn: { readonly asked: readonly string[]; readonly approved: readonly string[] | null } | null;
}): ReactNode {
  const named = `${machineName({ host, service })}${reason === "" ? "" : ` (${reason})`}`;
  return (
    <div className="space-y-1 text-sm">
      <p className={`font-medium ${textPrimaryOnCanvas}`}>
        {event !== "approved" ? (
          <>
            <span className="capitalize">{event}</span>. {host} is not{" "}
            {signIn === null ? "logged in" : "signed in to Dispatch"}.
          </>
        ) : signIn === null ? (
          `Approved. ${machineName({ host, service })} can start ${service ? `worker pods as ${service}` : "agent sessions as you"}.`
        ) : signIn.approved === null ? (
          `Approved. ${named} is signed in to Dispatch. It asked for ${signInScopesText(signIn.asked)}; Machine logins below names the scopes approved.`
        ) : (
          `Approved. ${named} is signed in to Dispatch with ${signInScopesText(signIn.approved)}.`
        )}
      </p>
      {credentialId === null ? null : (
        <p className={textMutedOnCanvas}>Credential {credentialId}</p>
      )}
    </div>
  );
}

function BoxApproveDecision({ state }: { state: RecordResponse["state"] }): ReactNode {
  let message: string;
  switch (state) {
    case "approved":
      message =
        "Approved. This box sign-in was given approve, which it keeps until the sign-in is revoked in Settings.";
      break;
    case "denied":
      message = "Denied. This request granted no approve scope.";
      break;
    case "expired":
      message = "This request expired before anyone decided it.";
      break;
    case "revoked":
      message = "This box sign-in was revoked.";
      break;
    default:
      return null;
  }
  return <p className={`text-sm font-medium ${textPrimaryOnCanvas}`}>{message}</p>;
}

interface DecisionPress {
  readonly recordId: string;
  readonly code: string;
}

interface ApprovalPress extends DecisionPress {
  readonly scopes: readonly string[] | null;
}

function typedApproval({ code, scopes }: ApprovalPress): CredentialApproval {
  return scopes === null ? { code } : { code, scopes };
}

export function MachineLoginPage(): ReactNode {
  const [code, setCode] = useState("");
  const lookupErrorId = useId();
  const codeHeadingId = useId();
  const queryClient = useQueryClient();
  const [ticked, setTicked] = useState<readonly string[]>([]);
  const submitGuard = useSubmitGuard();

  const lookup = useKeyedWrite<RecordResponse, string>({
    inline: true,
    stored: false,
    label: () => "Lookup of a machine login code",
    onSettled: () => submitGuard.release(),
    onSuccess: (lookedUp) =>
      setTicked(
        (lookedUp === null ? null : signInScopes(lookedUp))?.filter(signInScopeStartsTicked) ?? []
      ),
    method: "POST",
    write: (lookupCode, bounds) => api.lookupMachineCredential(lookupCode, bounds),
  });
  const record = lookup.data ?? undefined;
  const boxApprove = record?.kind === "person_signin_approve";
  const lookedUpCode = lookup.variables ?? "";

  const approve = useKeyedWrite<RecordResponse, ApprovalPress>({
    request: (press) => credentialApprovalRequest(press.recordId, typedApproval(press)),
    target: () => undefined,
    write: (press, bounds) =>
      api.approveCredentialRecord(press.recordId, typedApproval(press), bounds),
    inline: true,
    stored: false,
    label: () => "Approval of a machine login",
    onSettled: () => submitGuard.release(),
    onSuccess: (decided, press) => {
      if (boxApprove) {
        void queryClient.invalidateQueries({ queryKey: signInsQuery().queryKey });
      } else {
        void queryClient.invalidateQueries({ queryKey: ["credential-pending"] });
        void queryClient.invalidateQueries({ queryKey: machineLoginsQuery().queryKey });
      }
      if (decided === null) lookup.mutate(press.code);
    },
  });
  const askedScopes = record === undefined ? null : signInScopes(record);
  const approval = {
    error: approve.error,
    isError: approve.isError,
    isPending: approve.isPending,
    mutate: () =>
      approve.mutate({
        code: lookedUpCode,
        recordId: record?.record_id ?? "",
        scopes: boxApprove
          ? ticked.filter((scope) => scope === BOX_SIGN_IN_APPROVE.id)
          : askedScopes === null
            ? null
            : ticked.filter((scope) => askedScopes.includes(scope)),
      }),
  };
  const deny = useKeyedWrite<RecordResponse, DecisionPress>({
    request: (press) => credentialDenialRequest(press.recordId, { code: press.code }),
    target: () => undefined,
    write: (press, bounds) =>
      api.denyCredentialRecord(press.recordId, { code: press.code }, bounds),
    inline: true,
    stored: false,
    label: () => "Denial of a machine login",
    onSettled: () => submitGuard.release(),
    onSuccess: (decided, press) => {
      if (!boxApprove) {
        void queryClient.invalidateQueries({ queryKey: ["credential-pending"] });
      }
      if (decided === null) lookup.mutate(press.code);
    },
  });
  const denial = {
    error: deny.error,
    isError: deny.isError,
    isPending: deny.isPending,
    mutate: () => deny.mutate({ code: lookedUpCode, recordId: record?.record_id ?? "" }),
  };

  useDocumentTitle("Machine logins · Dispatch");

  const emptyCode = code.trim() === "";
  const refusal =
    !lookup.isPending && emptyCode ? "Enter the code shown on the machine." : undefined;
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (lookup.isPending || emptyCode) return;
    submitGuard.guard(() => {
      approve.reset();
      deny.reset();
      lookup.mutate(code);
    });
  };
  const approved = approve.data ?? undefined;
  const denied = deny.data ?? undefined;
  const madeHere =
    approved !== undefined
      ? { credential_id: approved.decided?.credential_id ?? null, state: approved.state }
      : denied === undefined
        ? undefined
        : { credential_id: null, state: denied.state };
  const view =
    record === undefined
      ? undefined
      : madeHere === undefined
        ? { decided: record.decided, record }
        : {
            decided: { credential_id: madeHere.credential_id, event: madeHere.state },
            record: { ...record, state: madeHere.state },
          };

  return (
    <section className="space-y-6">
      <PageTitle>Machine logins</PageTitle>
      <section aria-labelledby={codeHeadingId} className="space-y-6">
        <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id={codeHeadingId}>
          Log in a machine
        </h2>
        <form className={`flex flex-wrap items-end gap-3 ${pressClearance}`} onSubmit={submit}>
          <Field
            label="Code shown on the machine"
            {...(lookup.isError ? { describedBy: lookupErrorId } : {})}
          >
            <Input
              mono
              onChange={(event) => {
                const cleaned = event.target.value
                  .toUpperCase()
                  .replaceAll(/[^A-Z0-9]/g, "")
                  .slice(0, 8);
                setCode(
                  cleaned.length > 4 ? `${cleaned.slice(0, 4)}-${cleaned.slice(4)}` : cleaned
                );
              }}
              placeholder="XXXX-XXXX"
              value={code}
            />
          </Field>
          <Button
            onClick={armHeldClick}
            pending={lookup.isPending}
            {...refusedFor(refusal)}
            type="submit"
            variant="primary"
          >
            {lookup.isPending ? "Looking up…" : "Look up"}
          </Button>
        </form>
        {lookup.isError ? (
          <p className={dangerText} id={lookupErrorId}>
            {doubtedNote(
              lookup.error,
              "the lookup of that code",
              "made",
              "Look up sends the code in the field as a new lookup."
            ) ?? apiErrorMessage(lookup.error, "Could not look up that code.")}
          </p>
        ) : null}
        {view === undefined ? null : (
          <div className="space-y-4">
            <CredentialRecordFacts
              onTickedChange={setTicked}
              record={view.record}
              ticked={ticked}
            />
            {boxApprove && view.record.state !== "pending" ? (
              <BoxApproveDecision state={view.record.state} />
            ) : view.record.state === "expired" ? (
              <p className={`text-sm font-medium ${textPrimaryOnCanvas}`}>
                This login expired before anyone decided it.
              </p>
            ) : view.decided !== null ? (
              <MachineLoginDecision
                credentialId={view.decided.credential_id}
                event={view.decided.event}
                host={view.record.identifiers?.[0] ?? ""}
                reason={view.record.reason}
                service={view.record.service}
                signIn={
                  askedScopes === null
                    ? null
                    : {
                        asked: askedScopes,
                        approved:
                          approved === undefined ? null : (approve.variables?.scopes ?? null),
                      }
                }
              />
            ) : view.record.state === "pending" ? (
              <CredentialDecisionButtons
                approve={view.record.service === null ? approval : undefined}
                deny={denial}
                submitGuard={submitGuard}
              />
            ) : null}
          </div>
        )}
      </section>
      <MachineLoginsSection />
    </section>
  );
}
