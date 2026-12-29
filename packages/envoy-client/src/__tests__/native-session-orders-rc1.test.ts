import { expect, test } from "bun:test";
import { copy, page, Rig, session } from "./native-session.test";
import { ack, currentReceipt, messages } from "./native-session-cases.test";

function orders(left: readonly number[]): readonly (readonly number[])[] {
  return left.length === 0
    ? [[]]
    : left.flatMap((number) =>
        orders(left.filter((other) => other !== number)).map((rest) => [number, ...rest])
      );
}

for (const order of orders([1, 2, 3, 4, 5])) {
  test(`RC1: answer order ${order.join(",")} preserves the prefix after every receipt and crash`, () => {
    const all = [copy(1), copy(2), copy(3), copy(4), copy(5)];
    const rig = new Rig().start().answer("mail", page(all));
    const done = new Set<number>();
    let receiptCount = 0;
    for (const number of order) {
      done.add(number);
      rig.word(`m${number}`, number === 2 || number === 5 ? "handled-before" : "handled");
      while (rig.calls("receipt").length > receiptCount) {
        receiptCount += 1;
        const request = currentReceipt(rig);
        const at = Number(request.places.get(session)?.seq ?? 0n);
        expect(
          all.filter((mail) => Number(mail.seq) <= at).every((mail) => done.has(Number(mail.seq)))
        ).toBe(true);
        const expected = [1, 2, 3, 4, 5].find((seq) => !done.has(seq)) ?? 6;
        expect(at).toBeLessThan(expected);
        const restarted = new Rig()
          .start()
          .answer("mail", page(all.filter(({ seq }) => Number(seq) > at)));
        for (const given of [...messages(restarted)]) {
          if (done.has(Number(given.slice(1)))) restarted.word(given, "handled-before");
        }
        expect(messages(restarted).filter((id) => !done.has(Number(id.slice(1))))).toEqual(
          all
            .filter(({ seq }) => Number(seq) > at && !done.has(Number(seq)))
            .map(({ message_id }) => message_id)
        );
        ack(rig);
      }
    }
    expect(rig.state.mailbox.answered?.seq).toBe(5n);
    expect(messages(rig)).toEqual(["m1", "m2", "m3", "m4", "m5"]);
  });
}
