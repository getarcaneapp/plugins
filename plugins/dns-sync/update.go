package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/miekg/dns"
)

const recordTTL = 60

type (
	server struct {
		conn   net.Conn
		client *dns.Client
		cfg    settings
		id     uuid.UUID
	}

	// rejection is an authenticated answer that affects one name. Other names can still sync.
	rejection struct {
		State  string
		Detail string
	}
)

var errNotAuth = errors.New("got NOTAUTH from the server, check the zone and the key")

func (r rejection) Error() string { return cmp.Or(r.Detail, r.State) }

// dial uses TCP. A lost UDP reply would leave the result of an update unknown.
func dial(ctx context.Context, cfg settings, id uuid.UUID) (*server, error) {
	client := &dns.Client{
		Net:        "tcp",
		Timeout:    5 * time.Second,
		TsigSecret: map[string]string{cfg.Key: cfg.Secret},
	}
	conn, err := client.DialContext(ctx, cfg.Server)
	if err != nil {
		return nil, fmt.Errorf("connect to DNS server: %w", err)
	}
	return &server{
		conn:   conn.Conn,
		client: client,
		cfg:    cfg,
		id:     id,
	}, nil
}

// publish follows the conflict rules of RFC 4703. Only a name with this machine's DHCID is ever changed.
// Prerequisites make each step atomic on the server, so records from anyone else stay untouched.
func (s *server) publish(ctx context.Context, name string, addrs []netip.Addr) error {
	// An update without changes tests the current records and leaves the zone serial alone.
	check := newUpdate(name)
	check.Used(append(addresses(name, addrs), s.dhcid(name)))
	if addrs[0].Is6() {
		check.RRsetNotUsed(sets(name, dns.TypeA))
	}
	if addrs[len(addrs)-1].Is4() {
		check.RRsetNotUsed(sets(name, dns.TypeAAAA))
	}
	if rcode, err := s.send(ctx, check); err != nil || rcode == dns.RcodeSuccess {
		return err
	}

	replace := newUpdate(name)
	replace.Used([]dns.RR{s.dhcid(name)})
	replace.RemoveRRset(sets(name, dns.TypeA, dns.TypeAAAA))
	replace.Insert(addresses(name, addrs))
	rcode, err := s.send(ctx, replace)
	if err != nil || rcode != dns.RcodeNXRrset {
		return result(rcode, err)
	}

	create := newUpdate(name)
	create.NameNotUsed(sets(name, dns.TypeANY))
	create.Insert(append(addresses(name, addrs), s.dhcid(name)))
	rcode, err = s.send(ctx, create)
	if err != nil || rcode != dns.RcodeYXDomain {
		return result(rcode, err)
	}

	marked := newUpdate(name)
	marked.RRsetUsed(sets(name, dns.TypeDHCID))
	rcode, err = s.send(ctx, marked)
	if err == nil && rcode == dns.RcodeSuccess {
		return rejection{State: exists, Detail: otherMachine}
	}
	if err == nil && rcode == dns.RcodeNXRrset {
		return rejection{State: exists}
	}
	return result(rcode, err)
}

func (s *server) withdraw(ctx context.Context, name string) error {
	remove := newUpdate(name)
	remove.Used([]dns.RR{s.dhcid(name)})
	remove.RemoveRRset(sets(name, dns.TypeA, dns.TypeAAAA, dns.TypeDHCID))
	rcode, err := s.send(ctx, remove)
	if err == nil && rcode == dns.RcodeNXRrset {
		return nil // Already gone, or someone else owns the name now.
	}
	return result(rcode, err)
}

func (s *server) send(ctx context.Context, msg *dns.Msg) (int, error) {
	msg.SetTsig(s.cfg.Key, s.cfg.Algorithm, 300, time.Now().Unix())
	// A reused dns.Conn mixes the previous signature into the next one. RFC 8945 signs each request on its own.
	reply, _, err := s.client.ExchangeWithConnContext(ctx, msg, &dns.Conn{Conn: s.conn})
	if reply != nil {
		if sig := reply.IsTsig(); sig != nil && sig.Error != dns.RcodeSuccess {
			return 0, fmt.Errorf("server rejected TSIG key %s with %s", s.cfg.Key, dns.RcodeToString[int(sig.Error)])
		}
		// Servers may leave this reply unsigned. It never counts as success.
		if reply.Rcode == dns.RcodeNotAuth {
			return 0, errNotAuth
		}
	}
	if err != nil {
		return 0, err
	}
	// The library verifies a signature only when there is one.
	if reply.IsTsig() == nil {
		return 0, errors.New("server sent an unsigned " + dns.RcodeToString[reply.Rcode] + " reply")
	}
	return reply.Rcode, nil
}

// dhcid follows RFC 4701: identifier type 2 (DUID), digest type 1 (SHA-256), then the digest of the DUID and the name.
func (s *server) dhcid(name string) dns.RR {
	wire := make([]byte, 255)
	end, _ := dns.PackDomainName(name, wire, 0, nil, false) // The name was validated before.
	digest := sha256.Sum256(slices.Concat([]byte{0, 4}, s.id[:], wire[:end]))
	return &dns.DHCID{
		Hdr:    header(name, dns.TypeDHCID),
		Digest: base64.StdEncoding.EncodeToString(append([]byte{0, 2, 1}, digest[:]...)),
	}
}

// newUpdate derives the zone from the name, so names from an earlier zone can still be withdrawn.
func newUpdate(name string) *dns.Msg {
	_, zone, _ := strings.Cut(name, ".")
	return new(dns.Msg).SetUpdate(zone)
}

func result(rcode int, err error) error {
	if err != nil || rcode == dns.RcodeSuccess {
		return err
	}
	if rcode == dns.RcodeRefused {
		return rejection{State: refused}
	}
	return rejection{State: failed, Detail: dns.RcodeToString[rcode]}
}

func header(name string, rrtype uint16) dns.RR_Header {
	return dns.RR_Header{
		Name:   name,
		Rrtype: rrtype,
		Class:  dns.ClassINET,
		Ttl:    recordTTL,
	}
}

func sets(name string, types ...uint16) []dns.RR {
	rrs := make([]dns.RR, 0, len(types))
	for _, rrtype := range types {
		rrs = append(rrs, &dns.ANY{Hdr: header(name, rrtype)})
	}
	return rrs
}

// addresses returns new records on every call because dns.Msg.Used clears their TTL.
func addresses(name string, addrs []netip.Addr) []dns.RR {
	rrs := make([]dns.RR, 0, len(addrs)+1)
	for _, addr := range addrs {
		if addr.Is4() {
			rrs = append(rrs, &dns.A{Hdr: header(name, dns.TypeA), A: addr.AsSlice()})
		} else {
			rrs = append(rrs, &dns.AAAA{Hdr: header(name, dns.TypeAAAA), AAAA: addr.AsSlice()})
		}
	}
	return rrs
}
