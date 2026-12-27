import { signInScopes } from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";

import type { RecordResponse } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import {
  checkboxAccent,
  quoteAccentBorder,
  quoteBodyText,
  textMutedOnCanvas,
} from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import {
  ACT_AS_YOU,
  BOX_SIGN_IN_APPROVE,
  signInScopeChoice,
} from "../settings/dispatch-scope-choices";
import { machineName } from "./logic/machineLogins";
import { shortThumbprint } from "./logic/signins";

const LIFETIME_UNITS: ReadonlyArray<{ seconds: number; unit: string }> = [
  { seconds: 86400, unit: "day" },
  { seconds: 3600, unit: "hour" },
  { seconds: 60, unit: "minute" },
];

function formatLifetime(seconds: number | null): string {
  if (seconds === null) {
    return "Until the session ends";
  }
  for (const { seconds: unitSeconds, unit } of LIFETIME_UNITS) {
    if (seconds >= unitSeconds) {
      const count = Math.round(seconds / unitSeconds);
      return `${count} ${unit}${count === 1 ? "" : "s"}`;
    }
  }
  return `${seconds} second${seconds === 1 ? "" : "s"}`;
}

const ANYONE_APPROVER = "anyone";

function Fact({ children, label }: { children: ReactNode; label: string }): ReactNode {
  return (
    <div>
      <dt className={textMutedOnCanvas}>{label}</dt>
      <dd className={`break-words font-medium ${textPrimaryOnCanvas}`}>{children}</dd>
    </div>
  );
}

function ScopeCheckbox({
  allows,
  checked,
  label,
  onCheckedChange,
}: {
  allows: string;
  checked: boolean;
  label: string;
  onCheckedChange: (checked: boolean) => void;
}): ReactNode {
  return (
    <div>
      <label className={`flex items-center gap-2 text-sm ${textPrimaryOnCanvas}`}>
        <input
          checked={checked}
          className={`size-4 shrink-0 rounded ${checkboxAccent}`}
          onChange={(event) => onCheckedChange(event.target.checked)}
          type="checkbox"
        />
        {label}
      </label>
      <p className={`ml-6 text-xs ${textMutedOnCanvas}`}>{allows}</p>
    </div>
  );
}

function DispatchSignInConsent({
  asked,
  onTickedChange,
  ticked,
}: {
  asked: readonly string[];
  onTickedChange: (scopes: string[]) => void;
  ticked: readonly string[];
}): ReactNode {
  return (
    <div className="space-y-3">
      {asked.length === 0 ? (
        <p className={`text-sm ${textPrimaryOnCanvas}`}>It asks for no scope.</p>
      ) : (
        <fieldset className="space-y-2">
          <legend className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>
            What this session or tool may do
          </legend>
          {asked.map((scope) => {
            const choice = signInScopeChoice(scope);
            return (
              <ScopeCheckbox
                allows={
                  choice?.allows ??
                  "This page does not know what this scope allows: tick it only if you do."
                }
                checked={ticked.includes(scope)}
                key={scope}
                label={choice?.label ?? scope}
                onCheckedChange={(checked) =>
                  onTickedChange(
                    checked ? [...ticked, scope] : ticked.filter((held) => held !== scope)
                  )
                }
              />
            );
          })}
        </fieldset>
      )}
      <p className={`text-sm font-medium ${textPrimaryOnCanvas}`}>
        {asked.length === 0 ? (
          "Approving lets this session or tool write in Dispatch and work on Envoy as its own session within your projects, and it reads no secret."
        ) : (
          <>
            Whatever is ticked, approving lets this session or tool write in Dispatch and work on
            Envoy as its own session within your projects, and it reads no secret;{" "}
            {ACT_AS_YOU.label} adds acting as you.
          </>
        )}
      </p>
    </div>
  );
}

export function CredentialRecordFacts({
  onTickedChange,
  record,
  ticked,
}: {
  onTickedChange: (scopes: string[]) => void;
  record: RecordResponse;
  ticked: readonly string[];
}): ReactNode {
  const identifiers = record.identifiers ?? [];
  const askedDispatchScopes = signInScopes(record);
  const boxApprove = record.kind === "person_signin_approve";
  const thumbprint = record.thumbprint;
  return (
    <div className="space-y-4">
      <dl className="grid grid-cols-2 gap-3 text-sm">
        <Fact label="Kind">
          {boxApprove
            ? "Box sign-in approval"
            : askedDispatchScopes === null
              ? "Machine login"
              : "Dispatch sign-in"}
        </Fact>
        {boxApprove ? (
          <>
            <Fact label="Machine">{record.machine_account}</Fact>
            {thumbprint == null ? null : (
              <Fact label="Box key">
                <span className="font-mono" title={thumbprint}>
                  key {shortThumbprint(thumbprint)}
                </span>
              </Fact>
            )}
          </>
        ) : (
          <>
            <Fact label="Identifiers">{identifiers.join(", ")}</Fact>
            <Fact label="Lifetime">{formatLifetime(record.lifetime_seconds)}</Fact>
          </>
        )}
        <Fact label="Requested">
          <Timestamp at={record.requested_at} />
        </Fact>
        <Fact label="Expires">
          <Timestamp at={record.expires_at} />
        </Fact>
        {boxApprove ? null : <Fact label="Policy version">{record.rules_version}</Fact>}
        <Fact label="Approver">
          {record.approver === ANYONE_APPROVER ? "Anyone signed in to Dispatch" : record.approver}
        </Fact>
      </dl>
      {record.reason === "" ? null : (
        <div>
          <h2 className={`text-sm font-semibold ${textMutedOnCanvas}`}>
            The agent's stated reason
          </h2>
          <blockquote
            className={`mt-1 border-l-2 pl-3 text-sm whitespace-pre-wrap ${quoteAccentBorder} ${quoteBodyText}`}
          >
            {}
            {record.reason}
          </blockquote>
        </div>
      )}
      {record.state !== "pending" ? null : boxApprove ? (
        <ScopeCheckbox
          allows={BOX_SIGN_IN_APPROVE.allows}
          checked={ticked.includes(BOX_SIGN_IN_APPROVE.id)}
          label={BOX_SIGN_IN_APPROVE.label}
          onCheckedChange={(checked) => onTickedChange(checked ? [BOX_SIGN_IN_APPROVE.id] : [])}
        />
      ) : askedDispatchScopes === null ? (
        <p className={`text-sm font-medium ${textPrimaryOnCanvas}`}>
          {record.service
            ? `${machineName({ host: identifiers[0] ?? "", service: record.service })} is a service's login from before services logged in with their own Kubernetes token, and no one can approve it any more: deny it, or let it expire.`
            : `Approving lets ${machineName({ host: identifiers[0] ?? "", service: null })} start agent sessions as you.`}
        </p>
      ) : (
        <DispatchSignInConsent
          asked={askedDispatchScopes}
          onTickedChange={onTickedChange}
          ticked={ticked}
        />
      )}
    </div>
  );
}
