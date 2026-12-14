import { witness } from "./witness";

export default async function teardown() {
  // Static imports would move this load out of the teardown execution span.
  await witness("global-teardown", () => import("./teardown-dependency"));
}
