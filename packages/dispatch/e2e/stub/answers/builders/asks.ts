/** Builders for ask write answers. */
import { defineBuilder } from "../answer";

export const snoozeAsk = defineBuilder(
  {
    name: "snoozeAsk",
    route: "/api/v1/me/asks/{id}/snooze",
    method: "PUT",
    status: 200,
  },
  {
    snoozed_until: "2099-01-01T00:00:00Z",
  }
);
