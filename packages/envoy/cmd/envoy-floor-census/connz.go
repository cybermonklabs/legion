package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"
)

const (
	connzPageLimit = 1024
	connzPages     = 64
	connzBodyLimit = 16 << 20
	connzTimeout   = 10 * time.Second
)

type connection struct {
	CID   uint64 `json:"cid"`
	Name  string `json:"name"`
	User  string `json:"authorized_user"`
	Other bool   `json:"other,omitempty"`
}

type connzPage struct {
	ServerID    string        `json:"server_id"`
	Total       *int          `json:"total"`
	Offset      *int          `json:"offset"`
	Connections *[]connection `json:"connections"`
}

type serverRead struct {
	Server      string `json:"server"`
	ServerID    string `json:"server_id"`
	Total       int    `json:"total"`
	Pages       int    `json:"pages"`
	Complete    bool   `json:"complete"`
	Error       string `json:"error,omitempty"`
	connections []connection
}

type connzReader struct {
	client    *http.Client
	pageLimit int
}

func newConnzReader() connzReader {
	return connzReader{
		client:    &http.Client{Timeout: connzTimeout, Transport: &http.Transport{IdleConnTimeout: connzTimeout}},
		pageLimit: connzPageLimit,
	}
}

func (r connzReader) read(ctx context.Context, server hubServer) serverRead {
	read := serverRead{Server: server.name}
	err := r.readPages(ctx, server.url, &read)
	if err == nil && slices.ContainsFunc(read.connections, func(c connection) bool { return c.User == "" && !c.Other }) {
		err = errors.New("a connection names no user, so its kind cannot be read")
	}
	if err != nil {
		read.Error = err.Error()
	}
	read.Complete = err == nil
	return read
}

func (r connzReader) readPages(ctx context.Context, monitor string, read *serverRead) error {
	offset := 0
	for range connzPages {
		page, err := r.page(ctx, monitor, offset)
		if err != nil {
			return fmt.Errorf("the page at offset %d: %w", offset, err)
		}
		listed := *page.Connections
		if read.Pages == 0 {
			read.ServerID = page.ServerID
		} else {
			if page.ServerID != read.ServerID {
				return fmt.Errorf("the page at offset %d is of server %s, and the one before it of %s", offset, page.ServerID, read.ServerID)
			}
			if len(listed) == 0 || listed[0].CID != read.connections[len(read.connections)-1].CID {
				return fmt.Errorf("the page at offset %d does not begin with the last connection of the page before it", offset)
			}
			listed = listed[1:]
		}
		read.Pages++
		read.Total = *page.Total
		for _, c := range listed {
			if n := len(read.connections); n > 0 && c.CID <= read.connections[n-1].CID {
				return fmt.Errorf("the page at offset %d does not list each connection once, in the order of their ids", offset)
			}
			read.connections = append(read.connections, c)
		}
		n := len(read.connections)
		switch {
		case n == read.Total:
			return nil
		case n > read.Total:
			return fmt.Errorf("the server lists %d connections and counts %d", n, read.Total)
		case len(listed) == 0:
			return fmt.Errorf("the server lists %d connections of the %d it counts", n, read.Total)
		}
		offset = n - 1
	}
	return fmt.Errorf("the server's %d connections take more than %d pages", read.Total, connzPages)
}

func (r connzReader) page(ctx context.Context, monitor string, offset int) (connzPage, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		monitor+"/connz?auth=true&sort=cid&limit="+strconv.Itoa(r.pageLimit)+"&offset="+strconv.Itoa(offset), nil)
	if err != nil {
		return connzPage{}, err
	}
	response, err := r.client.Do(request)
	if err != nil {
		return connzPage{}, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return connzPage{}, fmt.Errorf("the server answered %s", response.Status)
	}
	var page connzPage
	if err := json.NewDecoder(io.LimitReader(response.Body, connzBodyLimit)).Decode(&page); err != nil {
		return connzPage{}, fmt.Errorf("read the answer: %w", err)
	}
	if page.ServerID == "" || page.Total == nil || page.Offset == nil || page.Connections == nil {
		return connzPage{}, errors.New("the answer is no list of a server's connections")
	}
	if *page.Offset != offset {
		return connzPage{}, fmt.Errorf("the server answered offset %d", *page.Offset)
	}
	return page, nil
}
