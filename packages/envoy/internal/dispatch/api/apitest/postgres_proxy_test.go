//go:build testhooks

package apitest

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"testing"
)

func TestThePostgresProxyRejectsMalformedFrameLengths(t *testing.T) {
	t.Parallel()
	for _, format := range []struct {
		name   string
		prefix []byte
		limit  uint32
		read   func(*bufio.Reader) ([]byte, error)
	}{
		{"startup", nil, 1048576, readStartupPacket},
		{"typed", []byte{'D'}, 67108864, readTypedMessage},
	} {
		t.Run(format.name, func(t *testing.T) {
			t.Parallel()
			for _, length := range []uint32{0, 3, format.limit + 1} {
				t.Run(fmt.Sprint(length), func(t *testing.T) {
					t.Parallel()
					packet := binary.BigEndian.AppendUint32(bytes.Clone(format.prefix), length)
					got, err := format.read(bufio.NewReader(bytes.NewReader(packet)))
					if got != nil || err == nil || err == io.EOF || err == io.ErrUnexpectedEOF {
						t.Fatalf("frame length %d returned %x, %v; want a rejected length without reading a payload", length, got, err)
					}
				})
			}
		})
	}
}

func TestThePostgresProxyPreservesLegitimateFramePayloads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		packet []byte
		read   func(*bufio.Reader) ([]byte, error)
	}{
		{"startup", []byte{0, 0, 0, 8, 0, 3, 0, 0}, readStartupPacket},
		{"typed empty", []byte{'1', 0, 0, 0, 4}, readTypedMessage},
		{"typed binary", []byte{'D', 0, 0, 0, 12, 0, 1, 0, 0, 0, 2, 0, 2}, readTypedMessage},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reader := bufio.NewReader(bytes.NewReader(append(bytes.Clone(row.packet), 0xa5)))
			got, err := row.read(reader)
			if err != nil || !bytes.Equal(got, row.packet) {
				t.Fatalf("read frame = %x, %v; want %x", got, err, row.packet)
			}
			if next, err := reader.ReadByte(); err != nil || next != 0xa5 {
				t.Fatalf("the byte after the frame = %x, %v; want a5", next, err)
			}
		})
	}
}
