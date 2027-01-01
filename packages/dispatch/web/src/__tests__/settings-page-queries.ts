import { spyOn } from "bun:test";

import { api } from "../api/client";
import * as push from "../features/push/browser-push";

export function stubUnrelatedQueries(admin = false) {
  const deviceQuery = push.pushDeviceQuery;
  return {
    getMe: spyOn(api, "getMe").mockResolvedValue({
      admin,
      kind: "user",
      person: "alice",
      member_kind: "full",
      scopes: [],
      cut: null,
      project: null,
      project_scope: null,
      service: null,
      session: null,
      sign_in_required: false,
    }),
    getCredentialCapabilities: spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: false,
    }),
    getDeliverySettings: spyOn(api, "getDeliverySettings").mockResolvedValue(null),
    getLegionDaemon: spyOn(api, "getLegionDaemon").mockResolvedValue(null),
    getPushPublicKey: spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: null }),
    pushDeviceQuery: spyOn(push, "pushDeviceQuery").mockImplementation((login) => ({
      ...deviceQuery(login),
      queryFn: async () => ({ subscription: null, on: false }),
    })),
    getSignIns: spyOn(api, "getSignIns").mockResolvedValue({ signins: [] }),
    listAgentTokens: spyOn(api, "listAgentTokens").mockResolvedValue([]),
    listProjectArchitectureSources: spyOn(api, "listProjectArchitectureSources").mockResolvedValue(
      []
    ),
    listProjectDefaultAssignees: spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]),
    listProjects: spyOn(api, "listProjects").mockResolvedValue([]),
    whoAmI: spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "0",
      kind: "user",
      login: "alice",
    }),
  };
}
