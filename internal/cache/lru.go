package cache

import (
	"container/list"
	"sync"
)

type entry struct {
	key  string
	data []byte
}

// ByteLRU is a thread-safe LRU cache bounded by total byte size (ideal for phones).
type ByteLRU struct {
	mu       sync.Mutex
	maxBytes int
	curBytes int
	items    map[string]*list.Element
	order    *list.List
}

// NewByteLRU creates a ByteLRU with the specified maximum memory budget in bytes.
func NewByteLRU(maxBytes int) *ByteLRU {
	if maxBytes < 64*1024 {
		maxBytes = 64 * 1024
	}
	return &ByteLRU{
		maxBytes: maxBytes,
		items:    make(map[string]*list.Element),
		order:    list.New(),
	}
}

// Get returns the cached slice and marks it most recently used.
func (c *ByteLRU) Get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*entry).data, true
}

// Set inserts or updates a key, evicting least recently used entries if needed.
func (c *ByteLRU) Set(key string, data []byte) {
	if len(data) == 0 || len(data) > c.maxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		old := el.Value.(*entry)
		c.curBytes -= len(old.data)
		old.data = data
		c.curBytes += len(data)
		c.order.MoveToFront(el)
	} else {
		el := c.order.PushFront(&entry{key: key, data: data})
		c.items[key] = el
		c.curBytes += len(data)
	}
	for c.curBytes > c.maxBytes && c.order.Len() > 0 {
		back := c.order.Back()
		if back == nil {
			break
		}
		ev := back.Value.(*entry)
		c.order.Remove(back)
		delete(c.items, ev.key)
		c.curBytes -= len(ev.data)
	}
}

// Delete removes a single entry if present.
func (c *ByteLRU) Delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		ev := el.Value.(*entry)
		c.order.Remove(el)
		delete(c.items, ev.key)
		c.curBytes -= len(ev.data)
	}
}

// Clear drops all cached entries.
func (c *ByteLRU) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = make(map[string]*list.Element)
	c.order.Init()
	c.curBytes = 0
}

// BytesUsed returns current memory held by cached items.
func (c *ByteLRU) BytesUsed() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.curBytes
}
