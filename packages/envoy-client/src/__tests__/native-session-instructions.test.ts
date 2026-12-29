import { expect, test } from "bun:test";
import { agentInputSubject } from "@legion/contracts/envoy-native";
import { copy, page, Rig, session } from "./native-session.test";
import { ack, currentReceipt, messages } from "./native-session-cases.test";

const other = "01a2679b-d3f9-7552-956c-c99340dccb93";
const subjects = [
  ["own", agentInputSubject("acme", session, "instruction"), undefined],
  ["other_session", agentInputSubject("acme", other, "instruction"), "other_session"],
  ["project_mismatch", agentInputSubject("else", session, "instruction"), "project_mismatch"],
  ["malformed", `notifications.legion.acme.input.v1.${session}`, "malformed"],
  [
    "unsupported_version",
    `notifications.legion.acme.input.v2.${session}.instruction`,
    "unsupported_version_or_kind",
  ],
  [
    "unsupported_kind",
    `notifications.legion.acme.input.v1.${session}.future`,
    "unsupported_version_or_kind",
  ],
] as const;

for (const source of ["page", "live"] as const) {
  for (const [name, origin_subject, reason] of subjects) {
    test(`NF3: ${source} ${name} instruction is judged alone between ordinary messages`, () => {
      const copies = [copy(1), copy(2, { origin_subject }), copy(3)];
      const rig = new Rig().start();
      if (source === "page") rig.answer("mail", page(copies));
      else {
        rig.answer("mail", page());
        ack(rig);
        for (const mail of copies)
          rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: mail } }).run();
      }
      if (reason === undefined) {
        expect(messages(rig)).toEqual(["m1", "m2", "m3"]);
        expect(rig.calls("refuse")).toHaveLength(0);
        return;
      }
      expect(messages(rig)).toEqual(["m1", "m3"]);
      expect(rig.last("refuse").request).toEqual({
        verb: "refuse",
        request: {
          mailbox_id: "m1",
          session,
          seq: 2n,
          reason: { kind: "agent_input_refused", case: reason },
        },
      });
      const lines = rig.acts.filter((act) => act.kind === "line" && act.messageId === "m2");
      expect(lines).toHaveLength(1);
      expect(JSON.stringify(lines)).not.toContain("body");
      rig.word("m1", "handled").word("m3", "handled");
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
      ack(rig);
      rig.answer("refuse", { status: "refused" });
      ack(rig);
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(3n);
    });
  }
}
