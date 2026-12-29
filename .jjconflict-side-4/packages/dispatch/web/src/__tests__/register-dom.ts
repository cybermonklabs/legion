import { GlobalRegistrator } from "@happy-dom/global-registrator";

export const TEST_ORIGIN = "http://dispatch.test";

const { clearInterval, clearTimeout, setInterval, setTimeout } = globalThis;

GlobalRegistrator.register({ url: `${TEST_ORIGIN}/` });

Object.assign(globalThis, { clearInterval, clearTimeout, setInterval, setTimeout });
