import { type FormEvent, type KeyboardEvent, type MouseEvent, useRef } from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { rumTracking } from "./rum";

const SUBMIT_BUTTON = "button[data-timing-submit]";

/** Take the native event only if its form or marked button acts in the same task. */
export function usePressCapture(enabled = true, formId?: string) {
  const press = useRef<Event | undefined>(undefined);
  const remember = (event: Event) => {
    if (!enabled || !event.isTrusted || !rumTracking()) return;
    press.current = event;
    setTimeout(() => {
      if (press.current === event) press.current = undefined;
    }, 0);
  };
  const owns = (form: HTMLFormElement | null, host: HTMLElement): boolean =>
    form !== null &&
    (form === host || (formId !== undefined && form.id === formId && host.contains(form)));
  return {
    onClickCapture(event: MouseEvent<HTMLElement>) {
      if (event.defaultPrevented || !(event.target instanceof Element)) return;
      const button = event.target.closest<HTMLButtonElement>(SUBMIT_BUTTON);
      if (button === null || !owns(button.form, event.currentTarget)) return;
      // Enter can produce a click on the submit button. Keep the initiating key's timestamp.
      if (event.detail === 0 && (event.shiftKey || press.current?.type === "keydown")) return;
      remember(event.nativeEvent);
    },
    onKeyDownCapture(event: KeyboardEvent<HTMLElement>) {
      if (
        event.defaultPrevented ||
        event.key !== "Enter" ||
        event.shiftKey ||
        inputMethodKey(event)
      )
        return;
      const target = event.target;
      if (
        (target instanceof HTMLTextAreaElement ||
          target instanceof HTMLInputElement ||
          (target instanceof HTMLButtonElement && target.matches(SUBMIT_BUTTON))) &&
        owns(target.form, event.currentTarget)
      ) {
        remember(event.nativeEvent);
      }
    },
    take(event?: FormEvent<HTMLFormElement>): Event | undefined {
      const native = press.current;
      press.current = undefined;
      if (!enabled || event?.defaultPrevented) return;
      const submitter = (event?.nativeEvent as SubmitEvent | undefined)?.submitter;
      if (submitter != null && !submitter.matches(SUBMIT_BUTTON)) return;
      return native;
    },
  };
}
