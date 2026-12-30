import { type FakeSession, setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { machineSession } from "./machines";
import { sessionIds } from "./session-ids";

export const asker = {
  actor: { id: "e2e-keyboard-complete", kind: "session" as const },
  as: "agent" as const,
};

export const MACHINES = ["ledger-devbox", "mirror-laptop"] as const;

export async function seedTwoMachines(
  now: number,
  others: readonly FakeSession[] = []
): Promise<void> {
  const lastSeen = now - 30_000;
  await setLiveSessions([
    machineSession(sessionIds.observer, "Ledger watcher", { host: MACHINES[0], lastSeen }),
    machineSession(sessionIds.archivist, "Mirror archivist", { host: MACHINES[1], lastSeen }),
    ...others,
  ]);
}

export interface SpreadAsk {
  readonly askId: string;
  readonly priority: 1 | 2;
}

export async function seedAsksOverTwoProjects(): Promise<SpreadAsk[]> {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" });
  const seeded: SpreadAsk[] = [];
  for (const project of ["CORE", "OPS"]) {
    for (const priority of [1, 2] as const) {
      const issue = await createIssue({ project, title: `${project} rollout at P${priority}` });
      await patchIssue(issue.key, { priority });
      const ask = await createAsk(
        issue.key,
        { question: `Which window does ${project} replay at P${priority}?` },
        asker
      );
      seeded.push({ askId: ask.id, priority });
    }
  }
  return seeded;
}
