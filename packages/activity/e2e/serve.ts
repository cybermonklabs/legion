import { artifactDirectory, withFixture, withServer } from "../perf/support";
import { browserOriginPrefix, browserSources } from "./scenario";

const artifact = artifactDirectory();
const { promise: stopped, resolve: stop } = Promise.withResolvers<void>();
process.once("SIGTERM", stop);
try {
  await withFixture(
    async (fixture) => {
      await withServer(artifact, fixture, async (base) => {
        console.log(`${browserOriginPrefix}${base.origin}`);
        await stopped;
      });
    },
    { sources: browserSources }
  );
} finally {
  process.off("SIGTERM", stop);
}
