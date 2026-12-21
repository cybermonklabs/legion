import { useQuery } from "@tanstack/react-query";
import { useEffect } from "react";

import { api } from "../../api/client";
import { asksWaitingCountQuery } from "../../api/queries";
import { waitingOnYou } from "../inbox/BlockedOnYou";
import { pushDeviceQuery } from "./browser-push";

export function PushBrowser({ login }: { login: string }): null {
  const { data: device } = useQuery(pushDeviceQuery(login));
  const registration = device?.registration;
  const { data: count, dataUpdatedAt } = useQuery({ ...asksWaitingCountQuery(), enabled: false });

  useEffect(() => {
    if (count !== undefined) void navigator.setAppBadge?.(count).catch(() => undefined);
  }, [count]);

  // An answer and a new ask can refresh this read without changing the count.
  useEffect(() => {
    if (!registration || dataUpdatedAt === 0) return;
    let current = true;
    void registration
      .getNotifications()
      .then(async (notifications) => {
        if (
          !current ||
          !notifications.some((notification) => notification.tag.startsWith("ask-"))
        ) {
          return;
        }
        const inbox = await api.getInbox();
        if (!current) return;
        const tags = new Set(waitingOnYou(inbox, login).map((row) => `ask-${row.id}`));
        for (const notification of notifications) {
          if (notification.tag.startsWith("ask-") && !tags.has(notification.tag))
            notification.close();
        }
      })
      .catch(() => undefined);
    return () => {
      current = false;
    };
  }, [registration, dataUpdatedAt, login]);
  return null;
}
