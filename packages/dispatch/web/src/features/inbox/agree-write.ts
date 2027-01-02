import type { QueryClient } from "@tanstack/react-query";

import { myAgreementsKey } from "../../api/queries";
import { NEWER_ANSWER } from "../writes/conflicts";
import { type Shape, shape } from "../writes/tab-storage";
import { writesOf } from "../writes/useWrites";
import { defineWriteKind, ofKind, type WriteKind } from "../writes/write-kind";

export interface AgreePress {
  readonly agreed: boolean;
  readonly askId: string;
  readonly eventId: number;
}

const keptAgree = shape.record({
  agreed: shape.boolean,
  askId: shape.string,
  eventId: shape.number,
}) satisfies Shape<AgreePress>;

export const agreeTarget = ({ askId }: AgreePress) => `agreement:${askId}`;

const readMarks = (client: QueryClient) => client.invalidateQueries({ queryKey: myAgreementsKey });

const kind: WriteKind<AgreePress> = defineWriteKind<AgreePress>({
  conflictWords: { ASK_ANSWER_CHANGED: NEWER_ANSWER },
  kept: keptAgree,
  landed: (client, saved, _answer, awaited) => {
    const { agreed, eventId } = saved.detail;
    const writes = writesOf(client);
    for (const row of writes.picked({ target: agreeTarget(saved.detail) })) {
      const press = ofKind(row, kind)?.detail;
      const sameAct = press?.agreed === agreed && press.eventId === eventId;
      if (row.id < saved.id || sameAct) writes.supersede(row.id);
    }
    return awaited ? undefined : readMarks(client);
  },
  name: "agree",
});

export const agreeWrite = {
  detail: (press: AgreePress) => press,
  kind,
  onSuccess: (
    _saved: unknown,
    _press: AgreePress,
    _result: unknown,
    { client }: { readonly client: QueryClient }
  ) => readMarks(client),
  target: agreeTarget,
} as const;
