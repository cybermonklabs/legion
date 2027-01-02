import { lateParts } from "../../components/late-parts";
import { importProjectSettings } from "./project-settings-loader";

export const {
  load: loadProjectSettings,
  reset: resetProjectSettings,
  useParts: useProjectSettings,
} = lateParts(() => importProjectSettings());
