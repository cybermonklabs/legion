import { witness } from "./witness";

export default async function setup() {
  // Static imports cannot witness a module first loading during the hook's execution.
  await witness("global-setup", () => import("./setup-dependency"));
  return async () => {
    await witness("global-cleanup", () => import("./cleanup-dependency"));
  };
}
