// Copyright 2026 The NATS Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package archivecheck

import (
	"bytes"
	"errors"
	"time"
)

// Adapted from nats-server v2.15.3: server/client.go's sliceHeader and
// getHeaderKeyIndex, server/stream.go's getMessageTTL and parseMessageTTL,
// and server/util.go's parseInt64. Keep their raw, case-sensitive lookup and
// duration-first grammar, rather than normalizing headers through a map.
func messageTTL(headers []byte) (int64, error) {
	value := ttlValue(headers)
	if len(value) == 0 {
		return 0, nil
	}
	if bytes.EqualFold(value, []byte("never")) {
		return -1, nil
	}
	if duration, err := time.ParseDuration(string(value)); err == nil {
		if duration < time.Second {
			return 0, errors.New("invalid Nats-TTL")
		}
		return int64(duration.Seconds()), nil
	}
	var seconds int64
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return 0, errors.New("invalid Nats-TTL")
		}
		// Upstream parseInt64 accumulates in int64 without overflow checks,
		// then parseMessageTTL rejects a negative result. Preserve that rule.
		seconds = seconds*10 + int64(digit-'0')
	}
	if seconds < 0 {
		return 0, errors.New("invalid Nats-TTL")
	}
	return seconds, nil
}

func ttlValue(headers []byte) []byte {
	const key = "Nats-TTL"
	var offset int
	for {
		index := bytes.Index(headers[offset:], []byte(key))
		// This check is relative to offset, as in getHeaderKeyIndex. It also
		// rejects a key without the required preceding CRLF.
		if index < 2 {
			return nil
		}
		index += offset
		if index >= len(headers)-1 || headers[index-1] != '\n' || headers[index-2] != '\r' {
			offset = index + len(key)
			continue
		}
		if index+len(key) >= len(headers) {
			return nil
		}
		if headers[index+len(key)] != ':' {
			offset = index + len(key)
			continue
		}
		index += len(key) + 1
		for index < len(headers) && headers[index] == ' ' {
			index++
		}
		start := index
		for index < len(headers) {
			if headers[index] == '\r' && index < len(headers)-1 && headers[index+1] == '\n' {
				break
			}
			index++
		}
		return headers[start:index:index]
	}
}
