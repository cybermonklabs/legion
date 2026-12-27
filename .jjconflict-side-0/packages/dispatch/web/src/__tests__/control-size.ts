import { type ControlSize, controlPadding } from "../components/control-names";

export function drawnSize(control: Element): ControlSize | "a size of its own" {
  const drawn = control.className.split(/\s+/);
  const sizes: ControlSize[] = ["compact", "comfortable"];
  return (
    sizes.find((size) => controlPadding[size].split(" ").every((name) => drawn.includes(name))) ??
    "a size of its own"
  );
}
