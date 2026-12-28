import { GlobalRegistrator } from "@happy-dom/global-registrator";

export const TEST_ORIGIN = "http://dispatch.test";

const { clearInterval, clearTimeout, setInterval, setTimeout } = globalThis;

GlobalRegistrator.register({ url: `${TEST_ORIGIN}/` });

// happy-dom runs every zero-delay timeout from one shared timer. One that a row on the real clock
// started holds the zero-delay timeouts of the next row, whose fake clock then never fires them.
Object.assign(globalThis, { clearInterval, clearTimeout, setInterval, setTimeout });
