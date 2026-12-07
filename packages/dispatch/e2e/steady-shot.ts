import type { Locator } from "@playwright/test";

/** How many shots of a box are taken, at most, waiting for two in a row to match. */
const STEADY_SHOT_ATTEMPTS = 10;

/** A box in CSS pixels of the viewport. */
type Rect = { height: number; width: number; x: number; y: number };

/** A shot of `box` padded by `padding` CSS pixels on every side, with the box's rect and the clip
 *  shot, both in CSS pixels of the viewport. The clip is widened to whole CSS pixels, so its shot
 *  maps back to it exactly at any whole device pixel ratio. The shot is taken once two in a row
 *  match with the box in the same place: the page can shift for a frame between reading the box's
 *  rect and the shot, which would then show whatever passed under the box. Animations are stopped
 *  and the caret hidden (`page.screenshot`'s own default), so a shot shows a state and not a
 *  moment of it. `what` names the box for a failure. */
export async function steadyShotOf(
  box: Locator,
  padding: number,
  what: string
): Promise<{ clip: Rect; rect: Rect; shot: Buffer }> {
  let previous: { rect: Rect; shot: Buffer } | undefined;
  for (let attempt = 0; attempt < STEADY_SHOT_ATTEMPTS; attempt++) {
    await box.scrollIntoViewIfNeeded();
    // The scroll above waited for the box to be visible and still, so its rect is there.
    const rect = await box.boundingBox();
    if (rect === null) throw new Error(`${what} is not on the page`);
    const x = Math.floor(rect.x - padding);
    const y = Math.floor(rect.y - padding);
    const clip = {
      height: Math.ceil(rect.y + rect.height + padding) - y,
      width: Math.ceil(rect.x + rect.width + padding) - x,
      x,
      y,
    };
    const shot = await box.page().screenshot({ animations: "disabled", clip });
    if (
      previous?.shot.equals(shot) &&
      previous.rect.x === rect.x &&
      previous.rect.y === rect.y &&
      previous.rect.width === rect.width &&
      previous.rect.height === rect.height
    ) {
      return { clip, rect, shot };
    }
    previous = { rect, shot };
  }
  throw new Error(`${what} never held still for two shots in ${STEADY_SHOT_ATTEMPTS}`);
}
