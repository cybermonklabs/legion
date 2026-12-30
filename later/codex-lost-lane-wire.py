#!/usr/bin/env python3
"""Wire the real-host Codex lost-controller-lane proof into a scratch driver copy,
or apply source-bound negative controls to a scratch product copy.

Never edits the live workspace or shared driver.
"""

from __future__ import annotations

import argparse
import shutil
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
PROOF_FILE = HERE / "host-records-codex-lost-lane.ts"

STACK_ORIGIN_GUARD = (
    'listener_gate_origins=$(printf ",http://127.0.0.%s:$port_listener" {2..32})\n'
    'if [ -n "$access_broker" ]; then broker_listener_env+=(ENVOY_PUBLIC_URL="http://$advertise:$port_listener" ENVOY_PROOF_ORIGINS="${listener_gate_origins#,}"); fi\n'
)

SCHEDULE_ANCHOR = '  { host: "codex", case: "follows", name: "role-message", placement: ["local"] },\n'
SCHEDULE_ADDITION = (
    '  { host: "codex", case: "follows", name: "lost-controller-lane", placement: ["local"] },\n'
)

IMPORT_ANCHOR = 'import { codexCutOffTurn } from "./host-records-codex-cut-off";\n'
IMPORT_ADDITION = 'import { codexLostControllerLane } from "./host-records-codex-lost-lane";\n'

CASE_ANCHOR = """        case "follows/role-message": {
          const host = await this.started(dir);
          await roleMessage(
            host,
            this.relay,
            this.rig.listener,
            () => host.resume(),
            async (of, words) => {
              const rows = await this.shown(of, words);
              await of.idle();
              return rows;
            }
          );
          break;
        }
"""
CASE_ADDITION = """        case "follows/lost-controller-lane":
          await codexLostControllerLane(this, dir);
          break;
"""

# Source-bound registration fault; retarget final D only when this exact source still matches.
REG_FILE = Path("packages/envoy-client/src/stream-topics.ts")
REG_OLD = "  const role = controllerNoticeRole(topic);\n  if (role !== undefined) return !roles.includes(role);\n"
REG_NEW = "  const role = controllerNoticeRole(topic);\n  if (role !== undefined) return false;\n"

# Source-bound fault disabling ended-follow cutoff in consumer delivery while keeping registration clean.
STALE_FILE = Path("packages/envoy-client/src/host/follows.ts")
STALE_OLD = "    if (until !== undefined && mail.storedAtMs > until + FOLLOW_CLOCK_ALLOWANCE_MS) continue;\n"
STALE_NEW = "    // control(stale-frame): ignore ended follow cutoff\n"


def insert_after(path: Path, anchor: str, addition: str, marker: str) -> None:
    text = path.read_text(encoding="utf-8")
    if marker in text:
        return
    if anchor not in text:
        raise SystemExit(f"Anchor not found in {path}: {anchor!r}")
    path.write_text(text.replace(anchor, anchor + addition, 1), encoding="utf-8")


def replace_exact(path: Path, old: str, new: str, label: str) -> None:
    if not path.is_file():
        raise SystemExit(f"Control target file missing: {path}")
    text = path.read_text(encoding="utf-8")
    count = text.count(old)
    changed = text.count(new)
    if count == 0 and changed == 1:
        return
    if count != 1 or changed != 0:
        raise SystemExit(
            f"Expected exactly 1 original and 0 changed {label} anchors in {path}, "
            f"found {count} original and {changed} changed"
        )
    path.write_text(text.replace(old, new, 1), encoding="utf-8")


def wire_driver(driver_root: Path) -> None:
    if not PROOF_FILE.is_file():
        raise SystemExit(f"Missing proof file beside wire script: {PROOF_FILE}")
    lib = driver_root / "scripts" / "e2e" / "lib"
    schedules = lib / "host-records-codex-schedules.ts"
    scenarios = lib / "host-records-codex-scenarios.ts"
    stack = lib / "host-records-stack.sh"
    for required in (schedules, scenarios, stack, lib / "host-records-codex-code-mode.ts"):
        if not required.is_file():
            raise SystemExit(f"Driver copy is missing expected file: {required}")
    stack_text = stack.read_text(encoding="utf-8")
    if ("\n" + stack_text).count("\n" + STACK_ORIGIN_GUARD) != 1:
        raise SystemExit(
            f"Refusing driver stack {stack}: ListenerGate requires the exact "
            'ENVOY_PROOF_ORIGINS setting for http://127.0.0.{2..32}:$port_listener. '
            "Compose from the current overlay; this wire script never edits the shared stack."
        )

    shutil.copy2(PROOF_FILE, lib / PROOF_FILE.name)
    insert_after(schedules, SCHEDULE_ANCHOR, SCHEDULE_ADDITION, 'name: "lost-controller-lane"')
    insert_after(scenarios, IMPORT_ANCHOR, IMPORT_ADDITION, 'from "./host-records-codex-lost-lane"')
    insert_after(scenarios, CASE_ANCHOR, CASE_ADDITION, 'case "follows/lost-controller-lane":')
    print(f"wired codex/follows/lost-controller-lane into {driver_root}")


def apply_control(product_root: Path, fault: str) -> None:
    applied: list[str] = []
    if fault in ("registration", "both"):
        replace_exact(product_root / REG_FILE, REG_OLD, REG_NEW, "reachesPrivateStreamSubject")
        applied.append(f"registration ({REG_FILE})")
    if fault in ("stale-frame", "both"):
        replace_exact(product_root / STALE_FILE, STALE_OLD, STALE_NEW, "isFollowedMail until cutoff")
        applied.append(f"stale-frame ({STALE_FILE})")
    if not applied:
        raise SystemExit(f"Unknown fault mode: {fault}")
    print(f"applied negative control(s) {', '.join(applied)} in {product_root}")


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "driver_root",
        nargs="?",
        type=Path,
        help="Path to a scratch driver copy root (containing scripts/e2e/lib).",
    )
    parser.add_argument(
        "--control-product",
        type=Path,
        help="Path to a scratch product copy root to mutate for a negative control run.",
    )
    parser.add_argument(
        "--fault",
        choices=("registration", "stale-frame", "both"),
        default=None,
        help="Which source-bound fault to inject; needs --control-product (default there: registration).",
    )
    args = parser.parse_args(argv)
    if args.driver_root is None and args.control_product is None:
        parser.error("provide driver_root and/or --control-product")
    if args.fault is not None and args.control_product is None:
        parser.error("--fault needs --control-product")
    if args.driver_root is not None:
        wire_driver(args.driver_root.resolve())
    if args.control_product is not None:
        apply_control(args.control_product.resolve(), args.fault or "registration")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
