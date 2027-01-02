package acptap

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

func (t *tap) clientToAgent(clientIn io.Reader, agentIn io.WriteCloser) {
	defer agentIn.Close()
	r := bufio.NewReader(clientIn)
	var buf []byte
	for {
		line, err := readLine(r, buf)
		buf = line
		if len(line) > 0 {
			t.inMu.Lock()
			at := t.now()
			frame := bytes.TrimSuffix(line, []byte("\n"))
			t.noteRequest(frame)
			_, werr := agentIn.Write(line)
			t.logLine(at, dirClientToAgent, frame, werr)
			t.inMu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (t *tap) agentToClient(agentOut io.Reader, clientOut io.Writer) {
	r := bufio.NewReader(agentOut)
	var buf []byte
	for {
		line, err := readLine(r, buf)
		buf = line
		if len(line) > 0 {
			at := t.now()
			frame := bytes.TrimSuffix(line, []byte("\n"))
			_, werr := clientOut.Write(line)
			t.logLine(at, dirAgentToClient, frame, werr)
			for _, f := range t.firedBy(frame) {
				at := t.now()
				_, werr := clientOut.Write(append(f[:len(f):len(f)], '\n'))
				t.write(Record{TNs: at, Dir: dirInjected, Frame: f, Err: errText(werr)}, false)
			}
		}
		if err != nil {
			return
		}
	}
}

func readLine(r *bufio.Reader, buf []byte) ([]byte, error) {
	buf = buf[:0]
	for {
		chunk, err := r.ReadSlice('\n')
		buf = append(buf, chunk...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}
