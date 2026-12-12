// Register the DOM before setup.ts imports Testing Library, which captures document on load.
import { GlobalRegistrator } from "@happy-dom/global-registrator";
import { readFocusOptions } from "../../src/testing/focus-options";

// A reserved origin gives relative URLs a base without naming a live service.
GlobalRegistrator.register({ url: "http://design.test/" });
readFocusOptions();
