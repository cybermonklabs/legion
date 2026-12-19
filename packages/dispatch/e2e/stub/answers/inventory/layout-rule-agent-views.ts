/** The layout sweep's standalone agent views: the empty workspace, a seeded live conversation,
 *  and its uploaded picture. The replay comes from the same constants the seed publishes; the
 *  picture download uses the PNG bytes that the seed uploads, never a copied recording. */
import { createHash } from "node:crypto";

import { AGENT_STREAM_HISTORY_PROBE } from "@legion/contracts/agent-stream";

import { AGENT_PICTURE, LIVE_REPLAY_FRAMES } from "../../../layout-seed-texts";
import { ONE_PIXEL_PNG } from "../../../one-pixel-png";
import { agentMessages, agentStreamHistoryNoAnswer } from "../builders/agents";
import { agentArtifact, artifactPictureVersion } from "../builders/artifacts";
import { agentReplayFrame, agentResponderFrame, liveAgent } from "../builders/live";
import { references } from "../builders/references";
import { defineGetEntry } from "../get-entry";
import { layoutStressState } from "../states/layout-stress";
import { defineLiveEntry, type IdMap, type InventoryEntry } from "../types";
import { agentStatesEntry, alice, at, stress } from "./layout-stress";

const PICTURE = Buffer.from(ONE_PIXEL_PNG, "base64");
const SHA = createHash("sha256").update(PICTURE).digest("hex");
const WRITTEN = at("17:56:30.814295");

const picture = defineGetEntry(layoutStressState, {
  id: "layout-rule-agent-picture",
  answer: (ids) =>
    agentArtifact({
      id: ids.agentArtifactId,
      issue_key: null,
      project: "",
      session_id: ids.agentSession,
      ref_key: `agent/${ids.agentSession}/${ids.agentArtifactSlug}`,
      slug: ids.agentArtifactSlug,
      name: AGENT_PICTURE,
      kind: "image",
      primary: false,
      created_by: alice,
      created_at: at("17:56:30.815124"),
      versions: [
        {
          number: 1,
          named: false,
          summary: null,
          authors: [alice],
          created_at: WRITTEN,
          size: PICTURE.length,
          mime: "image/png",
          sha256: SHA,
          token: `sha256:${SHA}`,
        },
      ],
      approval: undefined,
    }),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/name" },
    { kind: "value", pointer: "/kind" },
    { kind: "length", pointer: "/versions" },
    { kind: "value", pointer: "/versions/0/number" },
    { kind: "value", pointer: "/versions/0/mime" },
    { kind: "value", pointer: "/versions/0/size" },
    { kind: "value", pointer: "/versions/0/sha256" },
  ],
  minted: ["/created_at", "/versions/0/created_at"],
  path: (ids) => `/api/v1/agents/${ids.agentSession}/artifacts/${ids.agentArtifactSlug}`,
});

const pictureVersion = defineGetEntry(layoutStressState, {
  id: "layout-rule-agent-picture-version",
  answer: () => artifactPictureVersion(),
  compare: [{ kind: "bytes" }],
  path: (ids) => `/api/v1/artifacts/${ids.agentArtifactId}/versions/1`,
});

const pictureRef = (ids: IdMap) =>
  `dispatch://agent/${ids.agentSession}/artifact/${ids.agentArtifactSlug}`;

const pictureReferences = defineGetEntry(layoutStressState, {
  id: "layout-rule-agent-picture-references",
  answer: (ids) =>
    references({
      node: {
        kind: "artifact",
        id: ids.agentArtifactId,
        ref: pictureRef(ids),
        made_by: [alice],
        made_at: at("17:56:30.815124"),
        changed_by: [alice],
        changed_at: WRITTEN,
        parent: { kind: "session", id: ids.agentSession },
        parent_version: null,
      },
      edges: [],
    }),
  compare: [
    { kind: "value", pointer: "/node/id" },
    { kind: "value", pointer: "/node/ref" },
    { kind: "length", pointer: "/edges" },
  ],
  minted: ["/node/made_at", "/node/changed_at"],
  path: "/api/v1/references",
  query: (ids) => ({ to: pictureRef(ids) }),
});

const messages = defineGetEntry(layoutStressState, {
  id: "layout-rule-agent-live-messages",
  answer: () => agentMessages(),
  compare: [{ kind: "length", pointer: "" }],
  path: (ids) => `/api/v1/agents/${ids.agentSession}/messages`,
});

const historyProbe = defineGetEntry(layoutStressState, {
  id: "layout-rule-agent-live-history-probe",
  answer: () => agentStreamHistoryNoAnswer(),
  compare: [
    { kind: "value", pointer: "/code" },
    { kind: "value", pointer: "/error" },
  ],
  path: (ids) => `/api/v1/agents/${ids.agentSession}/stream/history`,
  query: { before: AGENT_STREAM_HISTORY_PROBE },
});

const conversation = defineLiveEntry(layoutStressState, {
  id: "layout-rule-agent-live",
  answer: (ids) =>
    liveAgent([
      agentResponderFrame(),
      agentReplayFrame({ v: 1, session_id: ids.agentSession, frames: LIVE_REPLAY_FRAMES }),
    ]),
  compare: [{ kind: "value", pointer: "" }],
  minted: ["/0/sub", "/1/sub"],
  request: (ids) => ({
    subscribe: {
      type: "subscribe",
      sub: "agent-1",
      view: { kind: "agent", session_id: ids.agentSession },
    },
    principal: { kind: "user", login: "alice" },
  }),
});

/** The agent pages' agent states read, which names the session they open: the stress layer's
 *  eighth, the live session the seed publishes (`agentSession`). */
const sessionStates = agentStatesEntry("layout-stress-agent-states-11", [stress(7).session_id]);

export const layoutRuleAgentViewsInventory: readonly InventoryEntry[] = [
  picture,
  pictureVersion,
  pictureReferences,
  messages,
  historyProbe,
  conversation,
  sessionStates,
];
