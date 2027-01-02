import { freeze, STAGE_COLUMN } from "./page-structure";
import type { Preset } from "./page-words";

const OUTLINE_ON_A_PHONE = "max-[761px]:-mr-1 max-[761px]:-ml-2 max-[761px]:w-auto";

export const VIEW_COLUMNS: Readonly<Record<Preset, string>> = freeze({
  conversation: `${STAGE_COLUMN} ${OUTLINE_ON_A_PHONE}`,
  dashboard: STAGE_COLUMN,
  decisions: "mx-auto w-full max-w-[960px] min-w-0",
  plan: "mx-auto w-full max-w-[1300px] min-w-0 max-[761px]:max-w-[calc(100%-20px)]",
  spec: `mx-auto w-full max-w-[1080px] min-w-0 ${OUTLINE_ON_A_PHONE}`,
  threads: STAGE_COLUMN,
  verification:
    "mx-auto w-full min-w-0 max-w-[calc(100%-20px)] min-[761px]:w-[1180px] min-[761px]:max-w-[calc(100%-48px)]",
});
