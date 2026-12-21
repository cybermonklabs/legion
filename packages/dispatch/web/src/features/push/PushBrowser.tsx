import { useQuery } from "@tanstack/react-query";
import { useCallback, useEffect } from "react";

import { asksWaitingCountQuery, inboxQuery } from "../../api/queries";
import type { InboxRow } from "../../api/types";
import { waitingOnYou } from "../inbox/BlockedOnYou";
import { pushDeviceQuery } from "./browser-push";

export function PushBrowser({ login }: { login: string }): null {
  const { data: device } = useQuery(pushDeviceQuery(login));
  const registration = device?.registration;
  // An opted-out device can use the shell's count read without reading whole Inbox rows.
  const count = useQuery({ ...asksWaitingCountQuery(), enabled: false }).data;
  const waitingIDs = useCallback(
    (rows: InboxRow[]) =>
      waitingOnYou(rows, login)
        .map((row) => row.id)
        .sort(),
    [login]
  );
  const { data: waiting } = useQuery({
    ...inboxQuery(),
    enabled: Boolean(device?.subscription || device?.hasNotifications),
    select: waitingIDs,
  });

  useEffect(() => {
    if (count !== undefined) void navigator.setAppBadge?.(count).catch(() => undefined);
  }, [count]);

  useEffect(() => {
    if (!registration || !waiting) return;
    let current = true;
    void registration
      .getNotifications()
      .then((notifications) => {
        if (!current || notifications.length === 0) return;
        const tags = new Set(waiting.map((id) => `ask-${id}`));
        for (const notification of notifications) {
          if (notification.tag.startsWith("ask-") && !tags.has(notification.tag))
            notification.close();
        }
      })
      .catch(() => undefined);
    return () => {
      current = false;
    };
  }, [registration, waiting]);
  return null;
}
