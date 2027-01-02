#!/usr/bin/env python3
import argparse
import shutil
import struct
from pathlib import Path


def wal_checksum(data, seed, order):
    """Compute SQLite's rolling WAL checksum over pairs of 32-bit words."""
    first, second = seed
    for a, b in struct.iter_unpack(order + "II", data):
        first = (first + a + second) & 0xFFFFFFFF
        second = (second + b + first) & 0xFFFFFFFF
    return first, second


def replay(base, log, output, *, skip_frame=None):
    """Advance a plain database and yield (WAL generation, frame index) at each commit."""
    with base.open('rb') as source, log.open('rb') as records, output.open('xb+') as db:
        shutil.copyfileobj(source, db)
        db.flush()
        page_size = 0
        salts = b''
        generation = 0
        committed = 0
        pending = {}
        seen_frames = 0
        while len(index_bytes := records.read(4)) == 4:
            (index,) = struct.unpack('>I', index_bytes)
            if index == 0:
                header = records.read(32)
                if len(header) < 32:
                    break
                magic, _, page_size = struct.unpack_from('>III', header)
                if magic not in (0x377F0682, 0x377F0683) or not 512 <= page_size <= 65536 or page_size & (page_size - 1):
                    raise ValueError('invalid shadow WAL header')
                salts = header[16:24]
                order = ">" if magic & 1 else "<"
                checksum = wal_checksum(header[:24], (0, 0), order)
                if checksum != struct.unpack_from(">II", header, 24):
                    raise ValueError("shadow WAL header checksum mismatch")
                committed = 0
                generation += 1
                pending.clear()
                continue
            if not page_size:
                raise ValueError('shadow frame precedes its WAL header')
            frame = records.read(24 + page_size)
            if len(frame) < 24 + page_size:
                break
            page, commit_size = struct.unpack_from('>II', frame)
            if not page or frame[8:16] != salts:
                raise ValueError(f'invalid shadow frame {index}')
            if index <= committed:
                continue
            seen_frames += 1
            pending[index] = frame, seen_frames == skip_frame
            if not commit_size:
                continue
            frames = sorted(i for i in pending if i <= index)
            if len(frames) != index - committed or any(i != want for want, i in enumerate(frames, committed + 1)):
                raise ValueError(f'gaps before shadow commit at frame {index}')
            for i in frames:
                frame, _ = pending[i]
                checksum = wal_checksum(frame[:8], checksum, order)
                checksum = wal_checksum(memoryview(frame)[24:], checksum, order)
                if checksum != struct.unpack_from(">II", frame, 16):
                    raise ValueError(f"shadow WAL checksum mismatch at frame {i}")
            for i in frames:
                frame, skip = pending[i]
                (page,) = struct.unpack_from(">I", frame)
                if not skip and page <= commit_size:
                    db.seek((page - 1) * page_size)
                    db.write(memoryview(frame)[24:])
            db.truncate(commit_size * page_size)
            db.flush()
            pending.clear()
            committed = index
            yield generation, index


def main():
    parser = argparse.ArgumentParser(description='Replay a cgcow shadow WAL log into a new plain database.')
    parser.add_argument('base', type=Path)
    parser.add_argument('log', type=Path)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    commits = sum(1 for _ in replay(args.base, args.log, args.output))
    print(f"Replayed {commits} WAL commit records")
    if not commits:
        parser.exit(1, 'Shadow WAL log contained no committed frames\n')


if __name__ == '__main__':
    main()
