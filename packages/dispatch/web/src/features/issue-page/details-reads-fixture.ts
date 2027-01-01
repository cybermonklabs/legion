import { type Mock, spyOn } from "bun:test";

import { api } from "../../api/client";

export interface PinReads {
  readonly asks: Mock<typeof api.listIssueAsks>;
  readonly comments: Mock<typeof api.listComments>;
  readonly messages: Mock<typeof api.listIssueMessages>;
}

export interface DetailsReads {
  readonly getMyState: Mock<typeof api.getMyState>;
  readonly pinReads: PinReads;
  readonly restore: () => void;
}

export function emptyDetailsReads(): DetailsReads {
  const reads = [
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "listUsers").mockResolvedValue([]),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] }),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listSteps").mockResolvedValue({ issue: "CORE-1", tasks: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "getIssueDecisions").mockResolvedValue({
      decisions: [],
      document: null,
      entries: [],
      open_questions: [],
    }),
    spyOn(api, "getIssueCoverage").mockResolvedValue({
      gaps: [],
      has_plan: false,
      issue: "CORE-1",
      requirements: [],
      spec_artifact_id: "",
    }),
  ];
  const pinReads: PinReads = {
    asks: spyOn(api, "listIssueAsks").mockResolvedValue([]),
    comments: spyOn(api, "listComments").mockResolvedValue([]),
    messages: spyOn(api, "listIssueMessages").mockResolvedValue([]),
  };
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({
    "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
  });
  return {
    getMyState,
    pinReads,
    restore: () => {
      for (const spy of reads) spy.mockRestore();
      getMyState.mockRestore();
      for (const spy of Object.values(pinReads)) spy.mockRestore();
    },
  };
}
