package api

import (
	"crypto/sha256"
	"encoding/json"
	"sync"
	"time"

	"uplarr/internal/models"
)

// remotePool reuses one SFTP connection per connection config while the user
// browses, instead of a full SSH handshake and login on every click.
// shortcut: idle connections are only closed when the next remote request
// arrives, not on a timer; add a janitor if many distinct servers are browsed.
type remotePool struct {
	mu      sync.Mutex
	idle    time.Duration
	clients map[string]*pooledClient
}

type pooledClient struct {
	client SFTPClient
	users  int
	last   time.Time
}

func newRemotePool(idle time.Duration) *remotePool {
	return &remotePool{idle: idle, clients: make(map[string]*pooledClient)}
}

// poolKey identifies a connection config. It is hashed so credentials are not
// kept around as map keys in plain text.
func poolKey(req models.UploadRequest) string {
	b, _ := json.Marshal([]any{req.Host, req.Port, req.User, req.Password, req.KeyPath, req.SkipHostKeyVerification, req.RemoteDir})
	sum := sha256.Sum256(b)
	return string(sum[:])
}

// get returns a connected client and a release func that must be called with
// the operation's error. A failed operation drops the connection, so a server
// that closed it is reconnected on the next request.
func (p *remotePool) get(req models.UploadRequest) (SFTPClient, func(error), error) {
	key := poolKey(req)

	p.mu.Lock()
	p.pruneLocked(time.Now())
	pc, ok := p.clients[key]
	if ok {
		pc.users++
	}
	p.mu.Unlock()

	if !ok {
		c := NewSFTPClient(req)
		if err := c.Connect(); err != nil {
			return nil, nil, err
		}
		p.mu.Lock()
		if existing, raced := p.clients[key]; raced {
			existing.users++
			pc = existing
			c.Close()
		} else {
			pc = &pooledClient{client: c, users: 1}
			p.clients[key] = pc
		}
		p.mu.Unlock()
	}

	release := func(opErr error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		pc.users--
		pc.last = time.Now()
		if opErr != nil && p.clients[key] == pc {
			delete(p.clients, key)
		}
		if p.clients[key] != pc && pc.users == 0 {
			pc.client.Close()
		}
	}
	return pc.client, release, nil
}

func (p *remotePool) pruneLocked(now time.Time) {
	for k, pc := range p.clients {
		if pc.users == 0 && now.Sub(pc.last) > p.idle {
			pc.client.Close()
			delete(p.clients, k)
		}
	}
}
