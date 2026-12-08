import { appKeymap } from "@legion/design/shell/keymap";

/** Synthetic shortcuts with moving and stationary effects, registered for the reader rows. */
export function bindSampleKeys(): () => void {
  return appKeymap.register("global", [
    {
      effect: "moves the reader",
      id: "sample-focus",
      keys: "s",
      label: "Focus a control",
      run() {},
    },
    { effect: "moves nothing", id: "sample-write", keys: "1", label: "Write a value", run() {} },
    {
      effect: "moves the reader",
      id: "sample-tab",
      keys: "t c",
      label: "Sample tab",
      run() {},
    },
  ]);
}
