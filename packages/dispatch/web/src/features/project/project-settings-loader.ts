import type { ProjectSettings } from "./ProjectSettings";

export interface ProjectSettingsParts {
  readonly ProjectSettings: typeof ProjectSettings;
}

export const importProjectSettings = (): Promise<ProjectSettingsParts> =>
  import("./ProjectSettings");
