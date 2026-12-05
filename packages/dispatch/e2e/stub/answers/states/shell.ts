/** States of `e2e/shell.stub.e2e.ts`: `shell` is the project the app opens on, with the issue a
 *  failed page chunk leaves unreachable, the issue that has a margin, and enough projects that the
 *  navigation is taller than any viewport under test; `shell-whoami-fault` is a server whose event
 *  log's head cannot be read. */
import { defineState } from "../types";

export interface ShellScene {
  readonly lastProject: string;
  readonly person: string;
  readonly unreachable: string;
  readonly withMargin: string;
}

export const shellState = defineState({
  id: "shell",
  fixed: {
    lastProject: "P16",
    person: "alice",
    unreachable: "CORE-1",
    withMargin: "CORE-2",
    unreachableSpecId: "98f5a84a-96d8-4355-b3a3-073d231ae03e",
    marginSpecId: "5920ff3f-3051-4939-9fad-fef628fe985c",
  },
  scene: (ids): ShellScene => ({
    lastProject: ids.lastProject,
    person: ids.person,
    unreachable: ids.unreachable,
    withMargin: ids.withMargin,
  }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const unreachable = await api.createIssue({ project: "CORE", title: "Unreachable page" });
    const withMargin = await api.createIssue({ project: "CORE", title: "Has a margin" });
    // Enough projects that the navigation is taller than any viewport under test.
    let lastProject = "";
    for (let index = 0; index < 17; index += 1) {
      lastProject = `P${String(index).padStart(2, "0")}`;
      await api.createProject({ key: lastProject, name: `Project ${lastProject}` });
    }
    const [unreachableDetail, marginDetail] = await Promise.all([
      api.getIssue(unreachable.key),
      api.getIssue(withMargin.key),
    ]);
    return {
      lastProject,
      person: "alice",
      unreachable: unreachable.key,
      withMargin: withMargin.key,
      unreachableSpecId: unreachableDetail.primary_artifact_id,
      marginSpecId: marginDetail.primary_artifact_id,
    };
  },
});

/** A server whose read of the event log's head fails: `GET /auth/whoami` answers its own 503
 *  `EVENT_HEAD_READ_FAILED`, which the page cannot open past. The fault point is the server's test
 *  hook (`PUT /api/v1/_test/faults/event-head`), which the value test clears between states. */
export const shellWhoamiFaultState = defineState({
  id: "shell-whoami-fault",
  fixed: {},
  scene: () => ({}),
  make: async ({ api }) => {
    const response = await fetch(new URL("/api/v1/_test/faults/event-head", api.baseUrl), {
      method: "PUT",
      headers: {
        Authorization: `Bearer ${api.e2eAgentToken}`,
        Origin: api.dashboardOrigin,
      },
    });
    if (response.status !== 204) {
      throw new Error(
        `PUT /api/v1/_test/faults/event-head failed: ${response.status} ${await response.text()}`
      );
    }
    return {};
  },
});
