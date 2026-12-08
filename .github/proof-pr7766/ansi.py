#!/usr/bin/env python3
"""Strip terminal CSI and OSC sequences from stdin without changing the evidence file.

State spans input chunks and newlines, including OSC terminated by BEL or ESC backslash.
The byte filter leaves non-escape bytes untouched, including non-UTF-8 tool output.
"""
import sys


class AnsiStripper:
    def __init__(self):
        self.state = "text"
        self.csi = bytearray()

    def feed(self, data):
        out = bytearray()
        for byte in data:
            if self.state == "text":
                if byte == 27:
                    self.state = "escape"
                else:
                    out.append(byte)
            elif self.state == "escape":
                if byte == ord("["):
                    self.state = "csi"
                    self.csi[:] = b"\x1b["
                elif byte == ord("]"):
                    self.state = "osc"
                else:
                    out.append(27)
                    if byte != 27:
                        out.append(byte)
                        self.state = "text"
            elif self.state == "csi":
                self.csi.append(byte)
                if 0x40 <= byte <= 0x7e:
                    self.csi.clear()
                    self.state = "text"
                elif not 0x20 <= byte <= 0x3f:
                    out.extend(self.csi)
                    self.csi.clear()
                    self.state = "text"
            elif self.state == "osc":
                if byte == 7:
                    self.state = "text"
                elif byte == 27:
                    self.state = "osc-escape"
            elif self.state == "osc-escape":
                if byte in (7, ord("\\")):
                    self.state = "text"
                elif byte != 27:
                    self.state = "osc"
        return bytes(out)

    def finish(self):
        # Preserve an incomplete non-OSC escape; OSC payload is terminal metadata, not text.
        if self.state == "escape":
            return b"\x1b"
        return bytes(self.csi)


def main():
    stripper = AnsiStripper()
    while True:
        data = sys.stdin.buffer.read(65536)
        if not data:
            break
        sys.stdout.buffer.write(stripper.feed(data))
    sys.stdout.buffer.write(stripper.finish())


if __name__ == "__main__":
    main()
