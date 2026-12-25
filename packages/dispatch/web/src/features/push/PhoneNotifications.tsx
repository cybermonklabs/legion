import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ApiError, apiErrorMessage } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { heldChoice } from "../../components/held-press";
import { checkboxAccent } from "../../theme/classes";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { defineWriteKind, isLive, ofKind, useWriteSelection } from "../writes/write-store";
import {
  disablePush,
  enablePush,
  type PushDevice,
  permissionRefused,
  pushConfigQuery,
  pushDeviceQuery,
  pushUnsupportedReason,
} from "./browser-push";

type PushTurn = "on" | "off";

const pushTurnWrite = defineWriteKind<PushTurn>({
  kept: (value): value is PushTurn => value === "on" || value === "off",
  name: "push-device",
});

interface PushTurnPress {
  readonly turn: PushTurn;
  readonly key: string;
  readonly login: string;
  readonly current: PushDevice;
}

function pushSubject(login: string): string {
  return `push-device:${login}`;
}

export function PhoneNotifications(): ReactNode {
  const queries = useQueryClient();
  const login = useQuery(whoAmIQuery()).data?.login;
  const config = useQuery({ ...pushConfigQuery(), enabled: login !== undefined });
  const deviceQuery = pushDeviceQuery(login ?? "");
  const device = useQuery({ ...deviceQuery, enabled: login !== undefined });
  const subject = pushSubject(login ?? "");
  const running = useWriteSelection(subject, [{ subject }], (rows) => {
    for (let i = rows.length - 1; i >= 0; i -= 1) {
      const row = rows[i];
      const turn = row?.subject === subject && isLive(row) ? ofKind(row, pushTurnWrite) : undefined;
      if (turn !== undefined) return turn.detail;
    }
    return undefined;
  });
  const turnWrite = useKeyedWrite({
    detail: (press: PushTurnPress) => press.turn,
    inline: true,
    keyed: false,
    kind: pushTurnWrite,
    label: (press) =>
      press.turn === "on" ? "Phone notifications turned on" : "Phone notifications turned off",
    method: (press) => (press.turn === "on" ? "POST" : "DELETE"),
    subject: (press) => pushSubject(press.login),
    write: ({ current, key, login: pressedBy, turn }) =>
      turn === "off" && current.subscription && current.registration
        ? disablePush(current.registration, current.subscription, pressedBy)
        : enablePush(key, pressedBy),
    onError: (error, press) => {
      queries.setQueryData(pushDeviceQuery(press.login).queryKey, { ...press.current, error });
    },
    onSuccess: (next, press) => {
      if (next !== null) queries.setQueryData(pushDeviceQuery(press.login).queryKey, next);
    },
  });
  const failure = device.data?.error;
  if (
    login === undefined ||
    config.isPending ||
    config.data?.public_key === null ||
    (config.error instanceof ApiError && config.error.status === 404) ||
    (failure instanceof ApiError && failure.status === 404 && failure.code === "PUSH_OFF")
  ) {
    return null;
  }

  const key = config.data?.public_key;
  const current = device.data;
  const unsupported = pushUnsupportedReason();
  const on = current?.on ?? false;
  const held = running !== undefined || unsupported !== undefined || !key || !current;
  let reason =
    running === undefined ? unsupported : running === "on" ? "Turning on…" : "Turning off…";
  if (reason === undefined) {
    if (failure instanceof Error) {
      reason = failure.message;
    } else if (config.error) {
      reason = apiErrorMessage(config.error, "Could not read phone notification settings.");
    } else if (typeof Notification !== "undefined" && Notification.permission === "denied") {
      reason = permissionRefused;
    }
  }

  return (
    <section aria-labelledby="phone-notifications-heading">
      <h2
        className={`text-xl font-semibold ${textPrimaryOnCanvas}`}
        id="phone-notifications-heading"
      >
        Phone notifications
      </h2>
      <label className={`mt-3 flex items-center gap-2 text-sm font-medium ${textPrimaryOnCanvas}`}>
        {/* biome-ignore lint/plugin: a native checkbox input; the shared design's migration replaces it */}
        <input
          aria-describedby={reason ? "phone-notifications-status" : undefined}
          checked={on}
          className={`size-4 shrink-0 rounded-xs refused:opacity-50 ${checkboxAccent}`}
          {...heldChoice(held, () => {
            if (!key || !current) return;
            const turn = on && current.subscription && current.registration ? "off" : "on";
            turnWrite.mutate({ current, key, login, turn });
          })}
          type="checkbox"
        />
        Notify me on this device
      </label>
      {reason ? (
        <p
          className={`mt-1 text-sm ${textSecondaryOnCanvas}`}
          id="phone-notifications-status"
          role="status"
        >
          {reason}
        </p>
      ) : null}
    </section>
  );
}
