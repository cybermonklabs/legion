import { myAgreementsKey } from "../../api/queries";
import { defineWriteKind, writesOf } from "../writes/write-store";

export const agreeTarget = (askId: string) => `agreement:${askId}`;

export const agreeWrite = {
  detail: () => null,
  kind: defineWriteKind<null>({
    kept: (value): value is null => value === null,
    landed: (client, saved, _answer, awaited) => {
      const writes = writesOf(client);
      for (const row of writes.rows()) {
        if (row.target === saved.target) writes.supersede(row.id);
      }
      return awaited ? undefined : client.invalidateQueries({ queryKey: myAgreementsKey });
    },
    name: "agree",
  }),
} as const;
