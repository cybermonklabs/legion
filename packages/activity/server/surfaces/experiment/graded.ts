import type { Experiment } from "./contract";

/**
 * The experiment's CI grades: unknown, with the reason "no scoped grade read yet", because no
 * refresh step reads the scoped grade read
 * `events.experiment_grade_facts_scoped(project, experiment_id, since, until)`, which is reserved
 * and not deployed or granted yet. It reads nothing of the read model, so no preparation or grade
 * row that a kept read model holds is shown, and no repository, owner or experiment ID selects a
 * grade.
 */
export function readGraded(): Experiment["graded"] {
  return {
    repositories: [],
    functionsAdded: null,
    pointsAdded: null,
    coversWindow: false,
    reason: "no scoped grade read yet",
  };
}
