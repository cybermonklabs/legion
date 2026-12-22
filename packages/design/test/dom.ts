// The DOM the unit cases of src/ui read: happy-dom's window on the global object, registered
// before Testing Library loads, since it binds its queries to the document it finds then.
import { afterEach } from "bun:test";
import { GlobalRegistrator } from "@happy-dom/global-registrator";

GlobalRegistrator.register({ url: "http://design.test/" });
const { cleanup } = await import("@testing-library/react");
afterEach(cleanup);
