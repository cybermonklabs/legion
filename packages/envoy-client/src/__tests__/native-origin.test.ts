import { expect } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  AGENT_INPUT_REFUSED,
  type AgentInputRefusalCase,
  agentInputSubject,
  buildFanoutCopyHeader,
  msgIdPublicationId,
  type NativeHeaders,
} from "@legion/contracts/envoy-native";
import {
  activatedMachine,
  CONTEXT_CAP,
  CTX,
  IDENTITY_I,
  inheritedRead,
  live,
  OTHER_MAILBOX,
  OTHER_SID,
  OWN_MAILBOX,
  republished,
  roleCopyHeaders,
  roleFrame,
  SID,
  sessionCopyHeaders,
} from "../../test/native/frame-builders";
import { otherDescribe as describe, otherTest as test } from "../../test/native/row-kinds";
import {
  type AcceptedCopy,
  type FrameAcceptance,
  isAcceptedCopy,
} from "../native/frame-acceptance";
import { type CopyOrigin, copyOrigin } from "../native/origin";

// The origin the library verifies for an agent-input family copy, at the unit level: each copy
// passes the frame-acceptance rule first, and its origin comes from the accepted frame's headers
// alone.

const TOKEN = "infra";
const FAMILY = agentInputSubject(TOKEN, SID, "instruction");

function acceptedCopy(
  m: FrameAcceptance,
  headers: NativeHeaders,
  payload?: Uint8Array
): AcceptedCopy {
  const delivered = m
    .receive(live(headers, payload))
    .flatMap((d) =>
      (d.type === "deliver" || d.type === "role") && isAcceptedCopy(d.frame) ? [d.frame] : []
    );
  expect(delivered.length).toBe(1);
  return delivered[0] as AcceptedCopy;
}

/** The origin of an own-mailbox copy of `originSubject` from `originProject`. */
function ownCopyOrigin(originSubject: string, originProject = "INFRA"): CopyOrigin {
  return copyOrigin(
    acceptedCopy(
      activatedMachine(),
      republished(sessionCopyHeaders(11n, { originSubject, originProject }), 11n, 10n)
    )
  );
}

function refused(refusalCase: AgentInputRefusalCase): CopyOrigin {
  return { refused: { reason: AGENT_INPUT_REFUSED, case: refusalCase } };
}

describe("the verified origin of an accepted copy", () => {
  test("a family copy for this session in its own mailbox reaches the host with its token, session, kind and version", () => {
    expect(ownCopyOrigin(FAMILY)).toEqual({
      origin: {
        subject: FAMILY,
        project: "INFRA",
        agentInput: {
          token: TOKEN,
          project: "INFRA",
          session: SID,
          kind: "instruction",
          version: "v1",
        },
      },
    });
  });

  test("a peer message whose body names an instruction is ordinary input with the origin fan-out stored, whatever its body says", () => {
    const source = agentSubject("INFRA", SID);
    const stored = buildFanoutCopyHeader({
      sourceSubject: source,
      sourceStreamId: "f".repeat(32),
      sourceSeq: 1011n,
      sessionContexts: [CTX],
      contextCap: CONTEXT_CAP,
      sender: "peer-session",
      publicationId: msgIdPublicationId("p".padEnd(32, "1")),
      originProject: "INFRA",
      mailboxSubject: OWN_MAILBOX,
      mailboxStreamId: IDENTITY_I,
      fencePartition: 0n,
      fenceSeq: 11n,
    });
    const body = new TextEncoder().encode(JSON.stringify({ kind: "instruction", subject: FAMILY }));
    expect(
      copyOrigin(acceptedCopy(activatedMachine(), republished(stored, 11n, 10n), body))
    ).toEqual({
      origin: { subject: source, project: "INFRA" },
    });
  });

  test("a family copy in a held role's mailbox is refused", () => {
    const copy = acceptedCopy(
      activatedMachine(),
      roleFrame(roleCopyHeaders(10n, { originSubject: FAMILY }), 11n)
    );
    expect(copyOrigin(copy)).toEqual(refused("role_mailbox"));
  });

  test("a family copy for another session in a predecessor's mailbox, read through an inherited read, is refused", () => {
    const originSubject = agentInputSubject(TOKEN, OTHER_SID, "instruction");
    const delivered = inheritedRead(
      activatedMachine(),
      sessionCopyHeaders(5n, { mailbox: OTHER_MAILBOX, originSubject }),
      5n
    ).flatMap((d) => (d.type === "deliver" && isAcceptedCopy(d.frame) ? [d.frame] : []));
    expect(delivered.length).toBe(1);
    expect(copyOrigin(delivered[0] as AcceptedCopy)).toEqual(refused("other_session"));
  });

  test("a family copy whose origin project is not its token's is refused", () => {
    expect(ownCopyOrigin(FAMILY, "LEGION")).toEqual(refused("project_mismatch"));
  });

  test("a family copy of version v2 or of an unknown kind is refused as unsupported", () => {
    expect(ownCopyOrigin(FAMILY.replace(".input.v1.", ".input.v2."))).toEqual(
      refused("unsupported_version_or_kind")
    );
    expect(ownCopyOrigin(FAMILY.replace(/instruction$/, "shutdown"))).toEqual(
      refused("unsupported_version_or_kind")
    );
  });

  test("a subject under the family's prefix with a wrong token count is refused as malformed, never ordinary input", () => {
    expect(ownCopyOrigin(`${FAMILY}.extra`)).toEqual(refused("malformed"));
  });

  test("a message of any other family is ordinary input", () => {
    expect(ownCopyOrigin("notifications.issue.INFRA.INFRA-1", "INFRA")).toEqual({
      origin: { subject: "notifications.issue.INFRA.INFRA-1", project: "INFRA" },
    });
  });
});
