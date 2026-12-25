import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ApiError, apiErrorMessage } from "../../api/client";
import { anyPendingMutation, useKeyedMutationState } from "../../api/pending-writes";
import { whoAmIQuery } from "../../api/queries";
import { pressOfWrite, pressWriteOut } from "../../components/focus-place";
import { heldChoice } from "../../components/held-press";
import { checkboxAccent } from "../../theme/classes";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import {
  disablePush,
  enablePush,
  type PushDevice,
  permissionRefused,
  pushConfigQuery,
  pushDeviceQuery,
  pushUnsupportedReason,
} from "./browser-push";

type PushTurnPress = {
  readonly login: string;
  readonly current: PushDevice;
  readonly writeOut: () => void;
} & (
  | { readonly turn: "on"; readonly key: string }
  | {
      readonly turn: "off";
      readonly registration: ServiceWorkerRegistration;
      readonly subscription: PushSubscription;
    }
);

export function PhoneNotifications(): ReactNode {
  const queries = useQueryClient();
  const login = useQuery(whoAmIQuery()).data?.login;
  const config = useQuery({ ...pushConfigQuery(), enabled: login !== undefined });
  const deviceQuery = pushDeviceQuery(login ?? "");
  const device = useQuery({ ...deviceQuery, enabled: login !== undefined });
  const running = useKeyedMutationState({
    filters: { exact: true, mutationKey: deviceQuery.queryKey, status: "pending" },
    select: (mutation) => (mutation.state.variables as PushTurnPress | undefined)?.turn,
  }).at(-1);
  const turnChange = useMutation({
    mutationKey: deviceQuery.queryKey,
    networkMode: "always",
    retry: false,
    mutationFn: (press: PushTurnPress) =>
      press.turn === "off"
        ? disablePush(press.registration, press.subscription, press.login)
        : enablePush(press.key, press.login),
    onError: (error, press) => {
      queries.setQueryData(pushDeviceQuery(press.login).queryKey, { ...press.current, error });
    },
    onSuccess: (next, press) => {
      queries.setQueryData(pushDeviceQuery(press.login).queryKey, next);
    },
    onSettled: (_next, _error, press) => press.writeOut(),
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
            if (anyPendingMutation(queries, { exact: true, mutationKey: deviceQuery.queryKey })) {
              return;
            }
            const writeOut = pressWriteOut(pressOfWrite());
            turnChange.mutate(
              on && current.subscription && current.registration
                ? {
                    turn: "off",
                    registration: current.registration,
                    subscription: current.subscription,
                    login,
                    current,
                    writeOut,
                  }
                : { turn: "on", key, login, current, writeOut }
            );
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
