package collector

import (
	"bufio"
	"os"
	"sort"
	"strings"
	"time"
)

type netRaw struct {
	rxBytes, rxPackets, rxErrors uint64
	txBytes, txPackets, txErrors uint64
}

type networkCollector struct {
	prev     map[string]netRaw
	prevTime time.Time
}

func newNetworkCollector() *networkCollector {
	return &networkCollector{prev: make(map[string]netRaw)}
}

func (n *networkCollector) collect() NetworkMetrics {
	now := time.Now()
	var m NetworkMetrics
	data, err := os.ReadFile("/proc/net/dev")
	if err == nil {
		raw := parseNetDev(string(data))
		elapsed := 0.0
		if !n.prevTime.IsZero() {
			elapsed = now.Sub(n.prevTime).Seconds()
		}

		// Determine if we have physical interfaces (eth*/ens*/enp*/wlan*)
		hasPhysical := false
		for name := range raw {
			if isPhysicalIface(name) {
				hasPhysical = true
				break
			}
		}

		names := make([]string, 0, len(raw))
		for name := range raw {
			if isExcludedIface(name) {
				continue
			}
			names = append(names, name)
		}
		sort.Strings(names)

		for _, name := range names {
			c := raw[name]
			isPrimary := (hasPhysical && isPhysicalIface(name)) || (!hasPhysical && !strings.HasPrefix(name, "tailscale"))
			iface := NetInterface{
				Name:      name,
				RxBytes:   c.rxBytes,
				TxBytes:   c.txBytes,
				RxPackets: c.rxPackets,
				TxPackets: c.txPackets,
				RxErrors:  c.rxErrors,
				TxErrors:  c.txErrors,
				IsPrimary: isPrimary,
			}
			if prev, ok := n.prev[name]; ok && elapsed > 0.1 {
				if c.rxBytes >= prev.rxBytes {
					iface.RxBps = round1(float64(c.rxBytes-prev.rxBytes) / elapsed)
				}
				if c.txBytes >= prev.txBytes {
					iface.TxBps = round1(float64(c.txBytes-prev.txBytes) / elapsed)
				}
			}
			if isPrimary {
				m.PrimaryRxBps += iface.RxBps
				m.PrimaryTxBps += iface.TxBps
				m.PrimaryRxTot += iface.RxBytes
				m.PrimaryTxTot += iface.TxBytes
				m.PrimaryIfaces = append(m.PrimaryIfaces, name)
			}
			m.Interfaces = append(m.Interfaces, iface)
		}

		m.PrimaryRxBps = round1(m.PrimaryRxBps)
		m.PrimaryTxBps = round1(m.PrimaryTxBps)
		n.prev = raw
		n.prevTime = now
	}

	m.TCP = collectTCPStates()
	return m
}

func parseNetDev(content string) map[string]netRaw {
	out := make(map[string]netRaw)
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		name := strings.TrimSpace(line[:colon])
		fields := strings.Fields(line[colon+1:])
		if len(fields) < 12 {
			continue
		}
		out[name] = netRaw{
			rxBytes:   parseU64(fields, 0),
			rxPackets: parseU64(fields, 1),
			rxErrors:  parseU64(fields, 2),
			txBytes:   parseU64(fields, 8),
			txPackets: parseU64(fields, 9),
			txErrors:  parseU64(fields, 10),
		}
	}
	return out
}

func isExcludedIface(name string) bool {
	return name == "lo" ||
		strings.HasPrefix(name, "veth") ||
		strings.HasPrefix(name, "br-") ||
		strings.HasPrefix(name, "docker")
}

func isPhysicalIface(name string) bool {
	return strings.HasPrefix(name, "eth") ||
		strings.HasPrefix(name, "ens") ||
		strings.HasPrefix(name, "enp") ||
		strings.HasPrefix(name, "wlan")
}

func collectTCPStates() TCPStates {
	var st TCPStates
	for _, p := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		part := parseProcNetTCP(string(data))
		st.Established += part.Established
		st.TimeWait += part.TimeWait
		st.Listen += part.Listen
		st.CloseWait += part.CloseWait
		st.Total += part.Total
	}
	return st
}

func parseProcNetTCP(content string) TCPStates {
	var st TCPStates
	scanner := bufio.NewScanner(strings.NewReader(content))
	first := true
	for scanner.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 {
			continue
		}
		st.Total++
		switch fields[3] {
		case "01":
			st.Established++
		case "06":
			st.TimeWait++
		case "0A":
			st.Listen++
		case "08":
			st.CloseWait++
		}
	}
	return st
}
