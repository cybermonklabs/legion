import { expect, test } from "bun:test";
import { within } from "@testing-library/react";

test("a style set on a grandparent reaches its grandchild's computed style at once", () => {
  const grandparent = document.body.appendChild(document.createElement("div"));
  try {
    const grandchild = grandparent
      .appendChild(document.createElement("div"))
      .appendChild(document.createElement("span"));
    expect(getComputedStyle(grandchild).visibility).not.toBe("hidden");
    grandparent.style.visibility = "hidden";
    expect(getComputedStyle(grandchild).visibility).toBe("hidden");
    grandparent.style.visibility = "visible";
    expect(getComputedStyle(grandchild).visibility).toBe("visible");
  } finally {
    grandparent.remove();
  }
});

test("a role query stops finding a button as soon as its grandparent is hidden", () => {
  const grandparent = document.body.appendChild(document.createElement("div"));
  try {
    const button = grandparent
      .appendChild(document.createElement("div"))
      .appendChild(document.createElement("button"));
    button.textContent = "Send";
    expect(within(grandparent).queryByRole("button", { name: "Send" })).toBe(button);
    grandparent.style.visibility = "hidden";
    expect(within(grandparent).queryByRole("button", { name: "Send" })).toBeNull();
  } finally {
    grandparent.remove();
  }
});
