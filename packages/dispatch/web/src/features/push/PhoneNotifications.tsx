import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { ApiError, api, apiErrorMessage } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { checkboxAccent } from "../../theme/classes";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import {
  disablePush,
  enablePush,
  permissionRefused,
  pushDeviceQuery,
  pushUnsupportedReason,
} from "./browser-push";

export function PhoneNotifications(): ReactNode {
  const queries = useQueryClient();
  const login = useQuery(whoAmIQuery()).data?.login;
  const config = useQuery({
    queryKey: ["push-config"],
    queryFn: () => api.getPushPublicKey(),
    enabled: login !== undefined,
    retry: false,
  });
  const deviceQuery = pushDeviceQuery(login ?? "");
  const device = useQuery({ ...deviceQuery, enabled: login !== undefined });
  const [changing, setChanging] = useState(false);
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
  const held = changing || unsupported !== undefined || !key || !current?.registration;
  const reason =
    unsupported ??
    (failure instanceof Error
      ? failure.message
      : config.error
        ? apiErrorMessage(config.error, "Could not read phone notification settings.")
        : typeof Notification !== "undefined" && Notification.permission === "denied"
          ? permissionRefused
          : undefined);

  return (
    <section aria-labelledby="phone-notifications-heading">
      <h2
        className={`text-xl font-semibold ${textPrimaryOnCanvas}`}
        id="phone-notifications-heading"
      >
        Phone notifications
      </h2>
      <label className={`mt-3 flex items-center gap-2 text-sm font-medium ${textPrimaryOnCanvas}`}>
        <input
          aria-describedby={reason ? "phone-notifications-status" : undefined}
          aria-disabled={held || undefined}
          checked={on}
          className={`size-4 shrink-0 rounded refused:opacity-50 ${checkboxAccent}`}
          onChange={async () => {
            if (held || !key || !current?.registration) return;
            setChanging(true);
            try {
              const next =
                on && current.subscription
                  ? await disablePush(current.registration, current.subscription, login)
                  : await enablePush(current.registration, key, login);
              queries.setQueryData(deviceQuery.queryKey, next);
            } catch (error) {
              queries.setQueryData(deviceQuery.queryKey, { ...current, on: false, error });
            } finally {
              setChanging(false);
            }
          }}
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
