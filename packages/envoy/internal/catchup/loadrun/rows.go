//go:build catchupload

package loadrun

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// Rows is one row array of a report. A load hands each complete row to the one goroutine that
// writes its rows to disk, and reads the rows back one at a time once that goroutine has ended; a
// decoded report and a fixture hold theirs in memory.
type Rows[T any] struct {
	held []T
	file *rowFile
}

// Len is the number of rows recorded.
func (r Rows[T]) Len() int {
	if r.file != nil {
		return int(r.file.count)
	}
	return len(r.held)
}

// All yields the rows in array order. A row that cannot be read back is yielded as an error, and
// ends the rows.
func (r Rows[T]) All() iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		if r.file == nil {
			for _, row := range r.held {
				if !yield(row, nil) {
					return
				}
			}
			return
		}
		for value, err := range r.file.values() {
			var row T
			if err == nil {
				err = json.Unmarshal(value, &row)
			}
			if !yield(row, err) || err != nil {
				return
			}
		}
	}
}

// MarshalJSONTo writes the rows as one array, or null where none was recorded, and holds one
// recorded row at a time.
func (r Rows[T]) MarshalJSONTo(enc *jsontext.Encoder) error {
	if r.file == nil {
		return jsonv2.MarshalEncode(enc, r.held)
	}
	if r.file.err != nil {
		return r.file.err
	}
	if r.file.count == 0 {
		return enc.WriteToken(jsontext.Null)
	}
	if err := enc.WriteToken(jsontext.BeginArray); err != nil {
		return err
	}
	for value, err := range r.file.values() {
		if err != nil {
			return err
		}
		if err := enc.WriteValue(value); err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndArray)
}

// UnmarshalJSONFrom reads an array of rows into memory.
func (r *Rows[T]) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	r.file = nil
	return jsonv2.UnmarshalDecode(dec, &r.held)
}

func (r Rows[T]) add(row T) {
	r.put(r.file.reserve(), row)
}

func (r Rows[T]) reserve() int64 {
	return r.file.reserve()
}

func (r Rows[T]) put(ordinal int64, row T) {
	r.file.queue.add(queuedRow{file: r.file, ordinal: ordinal, row: row})
}

type queuedRow struct {
	file    *rowFile
	ordinal int64
	row     any
}

type rowQueue struct {
	files   []*rowFile
	mu      sync.Mutex
	arrived *sync.Cond
	pending []queuedRow
	longest int
	sealed  bool
	written chan struct{}
}

func startRowQueue() *rowQueue {
	q := &rowQueue{written: make(chan struct{})}
	q.arrived = sync.NewCond(&q.mu)
	go q.write()
	return q
}

func (q *rowQueue) create(dir, name string, completesOutOfOrder bool) (*rowFile, error) {
	file, err := createRowFile(dir, name, completesOutOfOrder)
	if err != nil {
		return nil, err
	}
	file.queue = q
	q.files = append(q.files, file)
	return file, nil
}

func (q *rowQueue) add(row queuedRow) {
	q.mu.Lock()
	q.pending = append(q.pending, row)
	q.longest = max(q.longest, len(q.pending))
	q.mu.Unlock()
	q.arrived.Signal()
}

func (q *rowQueue) longestPending() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.longest
}

func (q *rowQueue) write() {
	defer close(q.written)
	var batch []queuedRow
	for {
		q.mu.Lock()
		for len(q.pending) == 0 && !q.sealed {
			q.arrived.Wait()
		}
		batch, q.pending = q.pending, batch[:0]
		q.mu.Unlock()
		if len(batch) == 0 {
			return
		}
		for _, queued := range batch {
			queued.file.put(queued.ordinal, queued.row)
		}
		clear(batch)
	}
}

func (q *rowQueue) finish() error {
	q.mu.Lock()
	q.sealed = true
	q.mu.Unlock()
	q.arrived.Signal()
	<-q.written
	var failed error
	for _, file := range q.files {
		failed = errors.Join(failed, file.flush())
	}
	return failed
}

func (q *rowQueue) close() error {
	failed := q.finish()
	for _, file := range q.files {
		failed = errors.Join(failed, file.close())
	}
	return failed
}

const rowPlaceBytes = 16

type rowFile struct {
	queue  *rowQueue
	data   *os.File
	places *os.File
	writer *bufio.Writer
	size   int64
	count  int64
	err    error
}

func createRowFile(dir, name string, completesOutOfOrder bool) (*rowFile, error) {
	data, err := os.Create(filepath.Join(dir, name+".jsonl"))
	if err != nil {
		return nil, err
	}
	file := &rowFile{data: data, writer: bufio.NewWriterSize(data, 64<<10)}
	if completesOutOfOrder {
		if file.places, err = os.Create(filepath.Join(dir, name+".places")); err != nil {
			return nil, errors.Join(err, data.Close())
		}
	}
	return file, nil
}

func (f *rowFile) reserve() int64 {
	f.count++
	return f.count - 1
}

func (f *rowFile) put(ordinal int64, row any) {
	if f.err != nil {
		return
	}
	body, err := json.Marshal(row)
	if err == nil && f.places != nil {
		var place [rowPlaceBytes]byte
		binary.LittleEndian.PutUint64(place[:8], uint64(f.size))
		binary.LittleEndian.PutUint64(place[8:], uint64(len(body)))
		_, err = f.places.WriteAt(place[:], ordinal*rowPlaceBytes)
	}
	if err == nil {
		_, err = f.writer.Write(body)
		f.size += int64(len(body)) + 1
	}
	if err == nil {
		err = f.writer.WriteByte('\n')
	}
	if err != nil {
		f.err = fmt.Errorf("record row %d in %s: %w", ordinal, f.data.Name(), err)
	}
}

func (f *rowFile) flush() error {
	if err := f.writer.Flush(); err != nil && f.err == nil {
		f.err = fmt.Errorf("record the last rows in %s: %w", f.data.Name(), err)
	}
	return f.err
}

func (f *rowFile) close() error {
	err := f.data.Close()
	if f.places != nil {
		err = errors.Join(err, f.places.Close())
	}
	return err
}

func (f *rowFile) values() iter.Seq2[jsontext.Value, error] {
	return func(yield func(jsontext.Value, error) bool) {
		if f.err != nil {
			yield(nil, f.err)
			return
		}
		open := f.sequential
		if f.places != nil {
			open = f.placed
		}
		next := open()
		for ordinal := range f.count {
			value, err := next()
			if err != nil {
				yield(nil, fmt.Errorf("read row %d of %d from %s: %w", ordinal, f.count, f.data.Name(), err))
				return
			}
			if !yield(value, nil) {
				return
			}
		}
	}
}

func (f *rowFile) sequential() func() (jsontext.Value, error) {
	rows := jsontext.NewDecoder(bufio.NewReaderSize(io.NewSectionReader(f.data, 0, f.size), 64<<10))
	return rows.ReadValue
}

func (f *rowFile) placed() func() (jsontext.Value, error) {
	places := bufio.NewReaderSize(io.NewSectionReader(f.places, 0, f.count*rowPlaceBytes), 64<<10)
	var body []byte
	return func() (jsontext.Value, error) {
		var place [rowPlaceBytes]byte
		if _, err := io.ReadFull(places, place[:]); err != nil {
			return nil, err
		}
		offset, length := binary.LittleEndian.Uint64(place[:8]), binary.LittleEndian.Uint64(place[8:])
		if length == 0 {
			return nil, errors.New("the row was never completed")
		}
		body = slices.Grow(body[:0], int(length))[:length]
		if _, err := f.data.ReadAt(body, int64(offset)); err != nil {
			return nil, err
		}
		return body, nil
	}
}
