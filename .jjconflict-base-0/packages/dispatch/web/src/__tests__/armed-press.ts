import { pressArmed } from "../components/focus-place";

export function disarm(): void {
  document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
}

export async function pressArms(press: () => Promise<unknown>): Promise<boolean> {
  disarm();
  if (pressArmed()) throw new Error("an earlier press is still armed");
  let arms = false;
  window.addEventListener("click", () => (arms = pressArmed()), { once: true });
  await press();
  return arms;
}
