package githubrest

import (
	"container/list"
	"sync"
)

type ETags struct {
	mu      sync.Mutex
	limit   int
	size    int
	entries map[string]*list.Element
	order   *list.List
}

type etagEntry struct {
	url  string
	etag string
	body []byte
	next string
}

func NewETags(limit int) *ETags {
	return &ETags{limit: limit, entries: map[string]*list.Element{}, order: list.New()}
}

func (e *ETags) lookup(url string) (etagEntry, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	element, ok := e.entries[url]
	if !ok {
		return etagEntry{}, false
	}
	e.order.MoveToFront(element)
	return *element.Value.(*etagEntry), true
}

func (e *ETags) keep(url, etag string, body []byte, next string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if element, ok := e.entries[url]; ok {
		e.remove(element)
	}
	if etag == "" || len(body) > e.limit {
		return
	}
	entry := &etagEntry{url: url, etag: etag, body: append([]byte(nil), body...), next: next}
	e.entries[url] = e.order.PushFront(entry)
	e.size += len(entry.body)
	for e.size > e.limit {
		e.remove(e.order.Back())
	}
}

func (e *ETags) remove(element *list.Element) {
	entry := element.Value.(*etagEntry)
	e.order.Remove(element)
	delete(e.entries, entry.url)
	e.size -= len(entry.body)
}
