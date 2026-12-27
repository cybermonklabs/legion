package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

const (
	connzPageLimit = 1024
	connzPages     = 64
	connzTimeout   = 10 * time.Second
	bodyLimit      = 16 << 20
)

type connection struct {
	CID  uint64 `json:"cid"`
	Name string `json:"name"`
	User string `json:"authorized_user"`
}

type connzPage struct {
	ServerID    string        `json:"server_id"`
	Total       *int          `json:"total"`
	Offset      *int          `json:"offset"`
	Connections *[]connection `json:"connections"`
}

// serverAnswer is what the census takes from one server, from its monitoring port or through the
// reader in its pod. It holds the connections that a record names and only a count of the others, so
// neither a record nor a reader's answer can tell anything of them.
type serverAnswer struct {
	ServerID    string       `json:"server_id"`
	Total       int          `json:"total"`
	Read        int          `json:"read"`
	Error       string       `json:"error,omitempty"`
	Connections []connection `json:"connections"`
}

type connzReader struct {
	client    *http.Client
	pageLimit int
}

func newConnzReader() connzReader {
	client := newClient()
	client.Timeout = connzTimeout
	return connzReader{client: client, pageLimit: connzPageLimit}
}

func (r connzReader) read(ctx context.Context, monitor string) serverAnswer {
	answer := serverAnswer{Connections: []connection{}}
	if err := r.readPages(ctx, monitor, &answer); err != nil {
		answer.Error = err.Error()
	}
	return answer
}

// readPages begins each page with the last connection of the page before it: a connection that closed
// between the two reads moves every later one up a place, and one of them would be on neither page.
func (r connzReader) readPages(ctx context.Context, monitor string, answer *serverAnswer) error {
	var last uint64
	kindUnread := false
	for n := range connzPages {
		offset := max(answer.Read-1, 0)
		page, err := r.page(ctx, monitor, offset)
		if err != nil {
			return fmt.Errorf("the page at offset %d: %w", offset, err)
		}
		listed := *page.Connections
		if n == 0 {
			answer.ServerID = page.ServerID
		} else {
			if page.ServerID != answer.ServerID {
				return fmt.Errorf("the page at offset %d is of server %s, and the one before it of %s", offset, page.ServerID, answer.ServerID)
			}
			if len(listed) == 0 || listed[0].CID != last {
				return fmt.Errorf("the page at offset %d does not begin with the last connection of the page before it", offset)
			}
			listed = listed[1:]
		}
		answer.Total = *page.Total
		for _, c := range listed {
			if answer.Read > 0 && c.CID <= last {
				return fmt.Errorf("the page at offset %d does not list each connection once, in the order of their ids", offset)
			}
			last = c.CID
			answer.Read++
			kindUnread = kindUnread || c.User == ""
			if listenerKind(c.User) != "" || isCallout(c.Name) {
				answer.Connections = append(answer.Connections, c)
			}
		}
		switch {
		case answer.Read == answer.Total:
			if kindUnread {
				return errors.New("a connection names no user, so its kind cannot be read")
			}
			return nil
		case answer.Read > answer.Total:
			return fmt.Errorf("the server lists %d connections and counts %d", answer.Read, answer.Total)
		case len(listed) == 0:
			return fmt.Errorf("the server lists %d connections of the %d it counts", answer.Read, answer.Total)
		}
	}
	return fmt.Errorf("the server's %d connections take more than %d pages", answer.Total, connzPages)
}

func (r connzReader) page(ctx context.Context, monitor string, offset int) (connzPage, error) {
	var page connzPage
	if err := getJSON(ctx, r.client, monitor+"/connz?auth=true&sort=cid&limit="+strconv.Itoa(r.pageLimit)+"&offset="+strconv.Itoa(offset), &page); err != nil {
		return connzPage{}, err
	}
	if page.ServerID == "" || page.Total == nil || page.Offset == nil || page.Connections == nil {
		return connzPage{}, errors.New("the answer is no list of a server's connections")
	}
	if *page.Offset != offset {
		return connzPage{}, fmt.Errorf("the server answered offset %d", *page.Offset)
	}
	return page, nil
}

func newClient() *http.Client {
	return &http.Client{Transport: &http.Transport{IdleConnTimeout: connzTimeout}}
}

func getJSON(ctx context.Context, client *http.Client, address string, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the answer is %s", response.Status)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, bodyLimit)).Decode(into); err != nil {
		return fmt.Errorf("read the answer: %w", err)
	}
	return nil
}
