import { GlobalRegistrator } from "@happy-dom/global-registrator";

export const TEST_ORIGIN = "http://dispatch.test";

GlobalRegistrator.register({ url: `${TEST_ORIGIN}/` });
