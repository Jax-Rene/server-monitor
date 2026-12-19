(() => {
  'use strict';

  const state = {
    range: '1h',
    paused: false,
    procSort: 'cpu',
    procFilter: '',
    snapshot: null,
    history: [],
    eventSource: null,
    pollTimer: null,
    authRequired: false,
    started: false,
  };

  const charts = {};
  const tooltipEl = document.getElementById('chart-tooltip');

  function fmtBytes(bytes, decimals = 1) {
    if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
    const k = 1024;
    const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
    const i = Math.min(Math.floor(Math.log(bytes) / Math.log(k)), units.length - 1);
    const val = bytes / Math.pow(k, i);
    const d = i === 0 ? 0 : (val >= 100 ? 0 : decimals);
    return `${val.toFixed(d)} ${units[i]}`;
  }

  function fmtSpeed(bps) {
    if (!Number.isFinite(bps) || bps <= 0) return '0 B/s';
    const k = 1024;
    const units = ['B/s', 'KB/s', 'MB/s', 'GB/s'];
    const i = Math.min(Math.floor(Math.log(bps) / Math.log(k)), units.length - 1);
    const val = bps / Math.pow(k, i);
    const d = i === 0 ? 0 : (val >= 100 ? 0 : 1);
    return `${val.toFixed(d)} ${units[i]}`;
  }

  function fmtUptime(sec) {
    if (!sec || sec < 0) return '--';
    const d = Math.floor(sec / 86400);
    const h = Math.floor((sec % 86400) / 3600);
    const m = Math.floor((sec % 3600) / 60);
    if (d > 0) return `${d}天 ${h}小时`;
    if (h > 0) return `${h}小时 ${m}分`;
    return `${m}分 ${sec % 60}秒`;
  }

  function fmtClock(ts, longRange) {
    const d = new Date(ts * 1000);
    const hh = String(d.getHours()).padStart(2, '0');
    const mm = String(d.getMinutes()).padStart(2, '0');
    const ss = String(d.getSeconds()).padStart(2, '0');
    if (longRange) {
      const mo = String(d.getMonth() + 1).padStart(2, '0');
      const da = String(d.getDate()).padStart(2, '0');
      return `${mo}-${da} ${hh}:${mm}`;
    }
    return `${hh}:${mm}:${ss}`;
  }

  function esc(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function setBarColor(el, pct, baseClass) {
    el.className = 'progress-fill ' + (
      pct >= 90 ? 'accent-red' :
      pct >= 80 ? 'accent-amber' :
      baseClass
    );
  }

  function toHistoryPoint(s) {
    let du = 0;
    if (s.disk && Array.isArray(s.disk.mounts)) {
      const root = s.disk.mounts.find(m => m.mountpoint === '/');
      if (root) du = root.usedPct;
    }
    return {
      ts: s.timestamp,
      cpu: s.cpu.usagePct,
      iow: s.cpu.iowaitPct,
      l1: s.cpu.load1,
      mem: s.memory.usedPct,
      swp: s.memory.swapUsedPct,
      rx: s.network.primaryRxBps,
      tx: s.network.primaryTxBps,
      dr: s.disk.io.readBytesPerSec,
      dw: s.disk.io.writeBytesPerSec,
      du,
    };
  }

  function renderSnapshot(s) {
    if (!s || !s.host) return;
    state.snapshot = s;

    // Header
    document.getElementById('hostname').textContent = s.host.hostname || 'unknown';
    const ipEl = document.getElementById('host-ip');
    if (s.host.publicIp) {
      ipEl.textContent = s.host.publicIp;
      ipEl.classList.remove('hidden');
    } else {
      ipEl.classList.add('hidden');
    }
    document.getElementById('host-meta').textContent =
      `${s.host.os} · ${s.host.kernel} · ${s.host.cpuModel}`;
    document.getElementById('uptime-pill').textContent = `运行 ${fmtUptime(s.host.uptimeSec)}`;
    document.getElementById('last-updated').textContent = `最后更新: ${fmtClock(s.timestamp, false)}`;

    // Alerts
    const alertsEl = document.getElementById('alerts-banner');
    if (Array.isArray(s.alerts) && s.alerts.length > 0) {
      alertsEl.classList.remove('hidden');
      alertsEl.innerHTML = s.alerts.map(a => `
        <div class="alert-chip ${esc(a.severity)}">
          <span class="alert-tag">${esc(a.severity)}</span>
          <strong>${esc(a.title)}</strong>
          <span class="alert-detail">${esc(a.detail)}</span>
        </div>
      `).join('');
    } else {
      alertsEl.classList.add('hidden');
      alertsEl.innerHTML = '';
    }

    // CPU KPI
    document.getElementById('cpu-cores').textContent = `${s.host.cpuCores} 核心`;
    document.getElementById('cpu-pct').textContent = `${s.cpu.usagePct.toFixed(1)}%`;
    document.getElementById('cpu-load').textContent =
      `Load ${s.cpu.load1.toFixed(2)} / ${s.cpu.load5.toFixed(2)} / ${s.cpu.load15.toFixed(2)}`;
    const cpuBar = document.getElementById('cpu-bar');
    cpuBar.style.width = `${Math.min(100, s.cpu.usagePct)}%`;
    setBarColor(cpuBar, s.cpu.usagePct, 'accent-cyan');
    document.getElementById('cpu-user').textContent = `${s.cpu.userPct.toFixed(1)}%`;
    document.getElementById('cpu-sys').textContent = `${s.cpu.sysPct.toFixed(1)}%`;
    document.getElementById('cpu-io').textContent = `${s.cpu.iowaitPct.toFixed(1)}%`;
    document.getElementById('cpu-steal').textContent = `${s.cpu.stealPct.toFixed(1)}%`;

    const coreBars = document.getElementById('cpu-core-bars');
    if (Array.isArray(s.cpu.perCorePct) && s.cpu.perCorePct.length <= 8) {
      coreBars.innerHTML = s.cpu.perCorePct.map((pct, i) => `
        <div class="core-bar-item">
          <span>C${i}</span>
          <div class="progress-track"><div class="progress-fill accent-cyan" style="width:${Math.min(100, pct)}%"></div></div>
          <span>${pct.toFixed(0)}%</span>
        </div>
      `).join('');
    } else {
      coreBars.innerHTML = '';
    }

    // Memory KPI
    document.getElementById('mem-pct').textContent = `${s.memory.usedPct.toFixed(1)}%`;
    document.getElementById('mem-used').textContent =
      `${fmtBytes(s.memory.usedBytes)} / ${fmtBytes(s.memory.totalBytes)}`;
    document.getElementById('mem-avail').textContent = `可用 ${fmtBytes(s.memory.availableBytes)}`;
    document.getElementById('mem-cache').textContent = fmtBytes(s.memory.buffCacheBytes);
    document.getElementById('mem-free').textContent = fmtBytes(s.memory.freeBytes);
    const memBar = document.getElementById('mem-bar');
    memBar.style.width = `${Math.min(100, s.memory.usedPct)}%`;
    setBarColor(memBar, s.memory.usedPct, 'accent-emerald');

    document.getElementById('swap-text').textContent = s.memory.swapTotalBytes > 0
      ? `${fmtBytes(s.memory.swapUsedBytes)} / ${fmtBytes(s.memory.swapTotalBytes)} (${s.memory.swapUsedPct.toFixed(1)}%)`
      : '未启用';
    document.getElementById('swap-bar').style.width = `${Math.min(100, s.memory.swapUsedPct)}%`;

    // Disk KPI
    const rootMount = (s.disk.mounts || []).find(m => m.mountpoint === '/') || (s.disk.mounts || [])[0];
    if (rootMount) {
      document.getElementById('disk-pct').textContent = `${rootMount.usedPct.toFixed(1)}%`;
      document.getElementById('disk-used').textContent =
        `${fmtBytes(rootMount.usedBytes)} / ${fmtBytes(rootMount.totalBytes)}`;
      document.getElementById('disk-avail').textContent = `剩余 ${fmtBytes(rootMount.availBytes)}`;
      const diskBar = document.getElementById('disk-bar');
      diskBar.style.width = `${Math.min(100, rootMount.usedPct)}%`;
      setBarColor(diskBar, rootMount.usedPct, 'accent-amber');
    }
    document.getElementById('disk-read').textContent = fmtSpeed(s.disk.io.readBytesPerSec);
    document.getElementById('disk-write').textContent = fmtSpeed(s.disk.io.writeBytesPerSec);
    document.getElementById('disk-iops').textContent =
      `${(s.disk.io.readIops + s.disk.io.writeIops).toFixed(0)}`;
    document.getElementById('disk-total-rw').textContent =
      `累计读 ${fmtBytes(s.disk.io.readTotalBytes)} · 写 ${fmtBytes(s.disk.io.writeTotalBytes)}`;

    // Network KPI
    const ifaces = s.network.primaryIfaces || [];
    document.getElementById('net-iface').textContent = ifaces.length ? ifaces.join(', ') : '-';
    document.getElementById('net-rx').textContent = fmtSpeed(s.network.primaryRxBps);
    document.getElementById('net-tx').textContent = fmtSpeed(s.network.primaryTxBps);
    document.getElementById('net-rx-total').textContent = fmtBytes(s.network.primaryRxTotal);
    document.getElementById('net-tx-total').textContent = fmtBytes(s.network.primaryTxTotal);
    document.getElementById('tcp-estab').textContent = s.network.tcp.established;
    document.getElementById('tcp-tw').textContent = s.network.tcp.timeWait;
    document.getElementById('tcp-listen').textContent = s.network.tcp.listen;

    // Docker
    renderDocker(s.docker);
    // Processes
    renderProcesses(s.processes || []);
    // Disk breakdown
    renderDiskDetails(s.disk);
    // Services & Interfaces
    renderServices(s.services || []);
    renderInterfaces(s.network.interfaces || []);
  }

  function renderDocker(d) {
    const sumEl = document.getElementById('docker-summary');
    const tbody = document.getElementById('docker-tbody');
    if (!d || !d.available) {
      sumEl.innerHTML = `<span class="pill err">Docker 不可用</span>`;
      tbody.innerHTML = `<tr><td colspan="8" class="empty">${esc(d?.error || '无法连接 /var/run/docker.sock')}</td></tr>`;
      return;
    }

    sumEl.innerHTML = `
      <span class="pill ok">运行 ${d.running}/${d.total}</span>
      ${d.healthy > 0 ? `<span class="pill ok">健康 ${d.healthy}</span>` : ''}
      ${d.unhealthy > 0 ? `<span class="pill err">异常 ${d.unhealthy}</span>` : ''}
      ${d.stopped > 0 ? `<span class="pill warn">停止 ${d.stopped}</span>` : ''}
      <span class="pill">总内存 <b>${fmtBytes(d.totalMemBytes)}</b></span>
      <span class="pill">总 CPU <b>${d.totalCpuPct.toFixed(1)}%</b></span>
    `;

    if (!d.containers || d.containers.length === 0) {
      tbody.innerHTML = `<tr><td colspan="8" class="empty">暂无容器</td></tr>`;
      return;
    }

    tbody.innerHTML = d.containers.map(c => {
      let badgeCls = 'running';
      let badgeTxt = c.state;
      if (c.health === 'healthy') { badgeCls = 'healthy'; badgeTxt = 'healthy'; }
      else if (c.health === 'unhealthy') { badgeCls = 'unhealthy'; badgeTxt = 'unhealthy'; }
      else if (c.health === 'starting') { badgeCls = 'starting'; badgeTxt = 'starting'; }
      else if (c.state !== 'running') { badgeCls = 'exited'; badgeTxt = c.state; }

      const memPct = c.memLimitBytes > 0 ? c.memPct : 0;
      const barCls = memPct >= 85 ? 'accent-red' : memPct >= 70 ? 'accent-amber' : 'accent-emerald';
      const memLimitTxt = c.memLimitBytes > 0 && c.memLimitBytes < 1e14 ? fmtBytes(c.memLimitBytes) : '∞';
      const ports = (c.ports || []).slice(0, 2).join(', ') || '-';
      const portsTitle = (c.ports || []).join(', ');

      return `
        <tr>
          <td>
            <div class="cell-name">${esc(c.name)}</div>
            <div class="cell-sub mono">${esc(c.id)}</div>
          </td>
          <td><div class="cell-sub mono" title="${esc(c.image)}">${esc(c.image)}</div></td>
          <td>
            <span class="status-badge ${badgeCls}">${esc(badgeTxt)}</span>
            <div class="cell-sub">${esc(c.status)}</div>
          </td>
          <td class="num">${c.state === 'running' ? c.cpuPct.toFixed(2) + '%' : '-'}</td>
          <td>
            <div class="mem-inline">
              <div class="mem-inline-top">
                <span>${c.state === 'running' ? fmtBytes(c.memUsedBytes) : '-'}</span>
                <span class="muted">${c.state === 'running' ? '/ ' + memLimitTxt : ''}</span>
              </div>
              <div class="progress-track thin">
                <div class="progress-fill ${barCls}" style="width:${c.state === 'running' ? Math.min(100, memPct) : 0}%"></div>
              </div>
            </div>
          </td>
          <td class="num">${c.state === 'running' ? `${fmtBytes(c.netRxBytes)} / ${fmtBytes(c.netTxBytes)}` : '-'}</td>
          <td class="num">${c.state === 'running' ? `${fmtBytes(c.blockRead)} / ${fmtBytes(c.blockWrite)}` : '-'}</td>
          <td><span class="cell-sub mono" title="${esc(portsTitle)}">${esc(ports)}</span></td>
        </tr>
      `;
    }).join('');
  }

  function renderProcesses(procs) {
    const tbody = document.getElementById('proc-tbody');
    const q = state.procFilter.trim().toLowerCase();
    let list = procs.filter(p => {
      if (!q) return true;
      return (p.name || '').toLowerCase().includes(q) ||
        (p.user || '').toLowerCase().includes(q) ||
        (p.command || '').toLowerCase().includes(q) ||
        String(p.pid).includes(q);
    });

    list.sort((a, b) => {
      if (state.procSort === 'mem') {
        if (b.memRss !== a.memRss) return b.memRss - a.memRss;
        return b.cpuPct - a.cpuPct;
      }
      if (b.cpuPct !== a.cpuPct) return b.cpuPct - a.cpuPct;
      return b.memRss - a.memRss;
    });

    list = list.slice(0, 20);
    if (list.length === 0) {
      tbody.innerHTML = `<tr><td colspan="7" class="empty">无匹配进程</td></tr>`;
      return;
    }

    tbody.innerHTML = list.map(p => `
      <tr>
        <td class="num muted">${p.pid}</td>
        <td class="cell-name">${esc(p.name)}</td>
        <td class="muted">${esc(p.user || '-')}</td>
        <td class="num" style="color:${p.cpuPct >= 20 ? 'var(--amber)' : p.cpuPct >= 5 ? 'var(--cyan)' : 'inherit'}">${p.cpuPct.toFixed(1)}%</td>
        <td class="num">${fmtBytes(p.memRss)} <span class="muted">(${p.memPct.toFixed(1)}%)</span></td>
        <td class="mono muted">${esc(p.state)}</td>
        <td><div class="cell-cmd" title="${esc(p.command)}">${esc(p.command)}</div></td>
      </tr>
    `).join('');
  }

  function renderDiskDetails(disk) {
    const mountsEl = document.getElementById('mounts-list');
    const mounts = disk.mounts || [];
    mountsEl.innerHTML = mounts.map(m => {
      const cls = m.usedPct >= 90 ? 'accent-red' : m.usedPct >= 80 ? 'accent-amber' : 'accent-cyan';
      return `
        <div class="mount-item">
          <div class="mount-head">
            <span class="mount-path">${esc(m.mountpoint)} <span class="muted">(${esc(m.fsType)} · ${esc(m.device)})</span></span>
            <span class="mount-nums">${fmtBytes(m.usedBytes)} / ${fmtBytes(m.totalBytes)} (${m.usedPct.toFixed(1)}%)</span>
          </div>
          <div class="progress-track">
            <div class="progress-fill ${cls}" style="width:${Math.min(100, m.usedPct)}%"></div>
          </div>
        </div>
      `;
    }).join('') || '<div class="muted">暂无挂载点</div>';

    const statusEl = document.getElementById('breakdown-status');
    if (disk.scanning) {
      statusEl.textContent = '正在扫描目录...';
    } else if (disk.breakdownAt > 0) {
      statusEl.textContent = `更新于 ${fmtClock(disk.breakdownAt, false)}`;
    } else {
      statusEl.textContent = '等待首次扫描';
    }

    const bdEl = document.getElementById('breakdown-list');
    const items = disk.breakdown || [];
    if (items.length === 0) {
      bdEl.innerHTML = '<div class="muted">后台正在统计目录占用，请稍候几秒...</div>';
      return;
    }
    const maxBytes = Math.max(...items.filter(x => !x.isSubdir).map(x => x.bytes), 1);
    const optBytes = (items.find(x => x.path === '/opt') || {}).bytes || maxBytes;

    // Interleave /opt subdirs right after /opt for intuitive drill-down
    const top = items.filter(x => !x.isSubdir);
    const optSubs = items.filter(x => x.isSubdir && x.parentPath === '/opt').slice(0, 6);
    const ordered = [];
    for (const item of top) {
      ordered.push(item);
      if (item.path === '/opt') {
        ordered.push(...optSubs);
      }
    }

    bdEl.innerHTML = ordered.map(it => {
      const denom = it.isSubdir ? optBytes : maxBytes;
      const pct = Math.min(100, (it.bytes / Math.max(denom, 1)) * 100);
      const cls = it.isSubdir ? 'accent-violet' : 'accent-amber';
      return `
        <div class="bd-item ${it.isSubdir ? 'sub' : ''}">
          <div class="bd-head">
            <span class="bd-path">${it.isSubdir ? '↳ ' : ''}${esc(it.path)}</span>
            <span class="bd-nums">${fmtBytes(it.bytes)}</span>
          </div>
          <div class="progress-track thin">
            <div class="progress-fill ${cls}" style="width:${pct.toFixed(1)}%"></div>
          </div>
        </div>
      `;
    }).join('');
  }

  function renderServices(services) {
    document.getElementById('services-count').textContent = `${services.length} 个服务`;
    const el = document.getElementById('services-list');
    if (services.length === 0) {
      el.innerHTML = '<div class="muted">暂无 systemd 服务数据</div>';
      return;
    }
    el.innerHTML = services.map(svc => {
      const ok = svc.activeState === 'active';
      const cls = ok ? 'active' : (svc.activeState === 'failed' ? 'failed' : 'inactive');
      return `
        <div class="service-item">
          <div style="min-width:0">
            <div class="service-name" title="${esc(svc.description)}">${esc(svc.name)}</div>
            <div class="service-meta">${svc.memoryBytes > 0 ? fmtBytes(svc.memoryBytes) : '-'} ${svc.uptimeSec > 0 ? '· ' + fmtUptime(svc.uptimeSec) : ''}</div>
          </div>
          <span class="status-badge ${cls}">${esc(svc.subState || svc.activeState)}</span>
        </div>
      `;
    }).join('');
  }

  function renderInterfaces(ifaces) {
    const el = document.getElementById('ifaces-list');
    if (!ifaces || ifaces.length === 0) {
      el.innerHTML = '<div class="muted">暂无网卡数据</div>';
      return;
    }
    el.innerHTML = ifaces.map(i => `
      <div class="iface-item">
        <div>
          <span class="iface-name">${esc(i.name)}</span>
          ${i.isPrimary ? '<span class="iface-tag">主网卡</span>' : ''}
        </div>
        <div class="iface-stats">
          <span style="color:var(--sky)">↓ ${fmtSpeed(i.rxBps)}</span>
          <span style="color:var(--rose)">↑ ${fmtSpeed(i.txBps)}</span>
          <span class="muted">总 ${fmtBytes(i.rxBytes)} / ${fmtBytes(i.txBytes)}</span>
        </div>
      </div>
    `).join('');
  }

  // Interactive Canvas Time-Series Chart
  class TimeSeriesChart {
    constructor(canvasId, config) {
      this.canvas = document.getElementById(canvasId);
      this.ctx = this.canvas.getContext('2d');
      this.config = config;
      this.points = [];
      this.hoverIdx = -1;
      this.pad = { top: 12, right: 12, bottom: 26, left: 54 };

      this.canvas.addEventListener('mousemove', (e) => this.onMove(e));
      this.canvas.addEventListener('mouseleave', () => this.onLeave());
    }

    setPoints(pts) {
      this.points = pts || [];
      this.draw();
    }

    resize() {
      const rect = this.canvas.parentElement.getBoundingClientRect();
      const dpr = Math.min(window.devicePixelRatio || 1, 2);
      const w = Math.max(100, Math.floor(rect.width));
      const h = Math.max(100, Math.floor(rect.height));
      if (this.canvas.width !== w * dpr || this.canvas.height !== h * dpr) {
        this.canvas.width = w * dpr;
        this.canvas.height = h * dpr;
        this.ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      }
      this.w = w;
      this.h = h;
    }

    onMove(e) {
      if (this.points.length < 2) return;
      const rect = this.canvas.getBoundingClientRect();
      const x = e.clientX - rect.left;
      const plotW = this.w - this.pad.left - this.pad.right;
      if (x < this.pad.left || x > this.w - this.pad.right) {
        this.onLeave();
        return;
      }
      const ratio = (x - this.pad.left) / Math.max(plotW, 1);
      const idx = Math.max(0, Math.min(this.points.length - 1, Math.round(ratio * (this.points.length - 1))));
      this.hoverIdx = idx;
      this.draw();

      const pt = this.points[idx];
      const longRange = state.range === '24h' || state.range === '7d' || state.range === '6h';
      const rows = this.config.series.map(s => `
        <div class="tt-row">
          <span style="color:${s.color}">${s.label}</span>
          <strong>${this.config.fmt(pt[s.key] || 0)}</strong>
        </div>
      `).join('');
      tooltipEl.innerHTML = `<div class="tt-time">${fmtClock(pt.ts, longRange)}</div>${rows}`;
      tooltipEl.classList.remove('hidden');
      const tx = Math.min(window.innerWidth - 190, e.clientX + 14);
      const ty = Math.max(12, e.clientY - 12);
      tooltipEl.style.left = `${tx}px`;
      tooltipEl.style.top = `${ty}px`;
    }

    onLeave() {
      this.hoverIdx = -1;
      tooltipEl.classList.add('hidden');
      this.draw();
    }

    draw() {
      this.resize();
      const ctx = this.ctx;
      const { w, h, pad } = this;
      ctx.clearRect(0, 0, w, h);

      const plotW = w - pad.left - pad.right;
      const plotH = h - pad.top - pad.bottom;

      // Determine Y scale
      let yMax = this.config.fixedMax || 0;
      if (!this.config.fixedMax) {
        for (const p of this.points) {
          for (const s of this.config.series) {
            const v = p[s.key] || 0;
            if (v > yMax) yMax = v;
          }
        }
        yMax = Math.max(yMax * 1.18, this.config.minMax || 1024);
      }

      // Grid lines + Y labels
      const steps = 4;
      ctx.font = '10.5px ui-monospace, SFMono-Regular, Menlo, monospace';
      ctx.textAlign = 'right';
      ctx.textBaseline = 'middle';
      for (let i = 0; i <= steps; i++) {
        const val = (yMax / steps) * i;
        const y = pad.top + plotH - (i / steps) * plotH;
        ctx.strokeStyle = 'rgba(148, 163, 184, 0.09)';
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(pad.left, y);
        ctx.lineTo(w - pad.right, y);
        ctx.stroke();

        ctx.fillStyle = '#64748b';
        ctx.fillText(this.config.fmtAxis(val), pad.left - 7, y);
      }

      if (this.points.length === 0) {
        ctx.fillStyle = '#64748b';
        ctx.textAlign = 'center';
        ctx.fillText('正在采集数据...', pad.left + plotW / 2, pad.top + plotH / 2);
        return;
      }

      const n = this.points.length;
      const xOf = (i) => n === 1 ? pad.left + plotW / 2 : pad.left + (i / (n - 1)) * plotW;
      const yOf = (v) => pad.top + plotH - (Math.min(Math.max(v, 0), yMax) / yMax) * plotH;

      // X labels
      const longRange = state.range === '24h' || state.range === '7d' || state.range === '6h';
      ctx.textAlign = 'center';
      ctx.textBaseline = 'top';
      ctx.fillStyle = '#64748b';
      const xTicks = Math.min(5, n);
      for (let t = 0; t < xTicks; t++) {
        const idx = xTicks === 1 ? 0 : Math.round((t / (xTicks - 1)) * (n - 1));
        const tx = xOf(idx);
        const clampedX = Math.max(pad.left + 22, Math.min(w - pad.right - 22, tx));
        ctx.fillText(fmtClock(this.points[idx].ts, longRange), clampedX, h - pad.bottom + 8);
      }

      // Draw each series
      for (const s of this.config.series) {
        if (n < 2) {
          const cx = xOf(0);
          const cy = yOf(this.points[0][s.key] || 0);
          ctx.fillStyle = s.color;
          ctx.beginPath();
          ctx.arc(cx, cy, 3, 0, Math.PI * 2);
          ctx.fill();
          continue;
        }

        // Fill gradient
        const grad = ctx.createLinearGradient(0, pad.top, 0, pad.top + plotH);
        grad.addColorStop(0, s.fillTop);
        grad.addColorStop(1, 'rgba(0, 0, 0, 0)');
        ctx.beginPath();
        ctx.moveTo(xOf(0), pad.top + plotH);
        for (let i = 0; i < n; i++) {
          ctx.lineTo(xOf(i), yOf(this.points[i][s.key] || 0));
        }
        ctx.lineTo(xOf(n - 1), pad.top + plotH);
        ctx.closePath();
        ctx.fillStyle = grad;
        ctx.fill();

        // Stroke line
        ctx.beginPath();
        for (let i = 0; i < n; i++) {
          const px = xOf(i);
          const py = yOf(this.points[i][s.key] || 0);
          if (i === 0) ctx.moveTo(px, py);
          else ctx.lineTo(px, py);
        }
        ctx.strokeStyle = s.color;
        ctx.lineWidth = 1.8;
        ctx.lineJoin = 'round';
        ctx.stroke();
      }

      // Hover crosshair
      if (this.hoverIdx >= 0 && this.hoverIdx < n) {
        const hx = xOf(this.hoverIdx);
        ctx.strokeStyle = 'rgba(226, 232, 240, 0.28)';
        ctx.setLineDash([3, 3]);
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(hx, pad.top);
        ctx.lineTo(hx, pad.top + plotH);
        ctx.stroke();
        ctx.setLineDash([]);

        for (const s of this.config.series) {
          const hy = yOf(this.points[this.hoverIdx][s.key] || 0);
          ctx.fillStyle = s.color;
          ctx.beginPath();
          ctx.arc(hx, hy, 3.5, 0, Math.PI * 2);
          ctx.fill();
          ctx.strokeStyle = '#0b101a';
          ctx.lineWidth = 1.5;
          ctx.stroke();
        }
      }
    }
  }

  function initCharts() {
    charts.cpu = new TimeSeriesChart('chart-cpu', {
      fixedMax: 100,
      fmt: v => `${v.toFixed(1)}%`,
      fmtAxis: v => `${v.toFixed(0)}%`,
      series: [
        { key: 'cpu', label: 'CPU %', color: '#22d3ee', fillTop: 'rgba(34, 211, 238, 0.22)' },
        { key: 'iow', label: 'IOWait %', color: '#f59e0b', fillTop: 'rgba(245, 158, 11, 0.16)' },
      ],
    });
    charts.mem = new TimeSeriesChart('chart-mem', {
      fixedMax: 100,
      fmt: v => `${v.toFixed(1)}%`,
      fmtAxis: v => `${v.toFixed(0)}%`,
      series: [
        { key: 'mem', label: '内存 %', color: '#34d399', fillTop: 'rgba(52, 211, 153, 0.22)' },
        { key: 'swp', label: 'Swap %', color: '#a78bfa', fillTop: 'rgba(167, 139, 250, 0.16)' },
      ],
    });
    charts.net = new TimeSeriesChart('chart-net', {
      minMax: 10 * 1024,
      fmt: v => fmtSpeed(v),
      fmtAxis: v => fmtSpeed(v).replace('/s', ''),
      series: [
        { key: 'rx', label: '下行 RX', color: '#38bdf8', fillTop: 'rgba(56, 189, 248, 0.22)' },
        { key: 'tx', label: '上行 TX', color: '#fb7185', fillTop: 'rgba(251, 113, 133, 0.16)' },
      ],
    });
    charts.disk = new TimeSeriesChart('chart-disk', {
      minMax: 10 * 1024,
      fmt: v => fmtSpeed(v),
      fmtAxis: v => fmtSpeed(v).replace('/s', ''),
      series: [
        { key: 'dr', label: '读取 Read', color: '#22d3ee', fillTop: 'rgba(34, 211, 238, 0.2)' },
        { key: 'dw', label: '写入 Write', color: '#f59e0b', fillTop: 'rgba(245, 158, 11, 0.18)' },
      ],
    });
  }

  function redrawCharts() {
    Object.values(charts).forEach(c => c.setPoints(state.history));
  }

  async function loadHistory(range) {
    try {
      const resp = await fetch(`/api/history?range=${encodeURIComponent(range)}`, { credentials: 'same-origin' });
      if (resp.status === 401) {
        showAuthOverlay();
        return;
      }
      if (!resp.ok) return;
      const data = await resp.json();
      if (Array.isArray(data.points)) {
        state.history = data.points;
        redrawCharts();
      }
    } catch (_) {
      // ignore transient error
    }
  }

  function setLiveStatus(online, text) {
    const pill = document.getElementById('live-pill');
    const txt = document.getElementById('live-text');
    pill.classList.toggle('offline', !online);
    txt.textContent = text;
  }

  function handleIncomingSnapshot(snap) {
    if (state.paused) return;
    renderSnapshot(snap);
    if (state.range === '15m' || state.range === '1h') {
      const pt = toHistoryPoint(snap);
      const last = state.history[state.history.length - 1];
      if (!last || pt.ts > last.ts) {
        state.history.push(pt);
        const maxKeep = state.range === '15m' ? 450 : 1800;
        if (state.history.length > maxKeep) {
          state.history = state.history.slice(state.history.length - maxKeep);
        }
        redrawCharts();
      }
    }
  }

  function startFallbackPolling() {
    if (state.pollTimer) return;
    state.pollTimer = setInterval(async () => {
      if (state.paused) return;
      try {
        const resp = await fetch('/api/snapshot', { credentials: 'same-origin' });
        if (resp.status === 401) {
          showAuthOverlay();
          return;
        }
        if (resp.ok) {
          const snap = await resp.json();
          handleIncomingSnapshot(snap);
          setLiveStatus(true, '轮询中');
        }
      } catch (_) {
        setLiveStatus(false, '离线');
      }
    }, 3000);
  }

  function stopFallbackPolling() {
    if (state.pollTimer) {
      clearInterval(state.pollTimer);
      state.pollTimer = null;
    }
  }

  function connectSSE() {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
    const es = new EventSource('/api/stream');
    state.eventSource = es;

    es.addEventListener('snapshot', (e) => {
      stopFallbackPolling();
      setLiveStatus(true, state.paused ? '已暂停' : '实时');
      try {
        const snap = JSON.parse(e.data);
        handleIncomingSnapshot(snap);
      } catch (_) {
        // ignore bad payload
      }
    });

    es.onopen = () => {
      stopFallbackPolling();
      setLiveStatus(true, state.paused ? '已暂停' : '实时');
    };

    es.onerror = () => {
      setLiveStatus(false, '重连中...');
      startFallbackPolling();
    };
  }

  let toastTimer = null;
  function showToast(msg, kind = 'ok') {
    const el = document.getElementById('toast');
    if (!el) return;
    el.textContent = msg;
    el.className = `toast ${kind}`;
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      el.classList.add('hidden');
    }, 4500);
  }

  async function loadAlertStatus() {
    const pill = document.getElementById('mail-pill');
    const btn = document.getElementById('test-mail-btn');
    if (!pill || !btn) return;
    try {
      const resp = await fetch('/api/alerts/status', { credentials: 'same-origin' });
      if (resp.status === 401) {
        showAuthOverlay();
        return;
      }
      if (!resp.ok) return;
      const st = await resp.json();
      if (st.email && st.email.enabled) {
        pill.textContent = '邮件告警已启用';
        pill.classList.add('enabled');
        const rcpts = (st.email.recipients || []).join(', ');
        pill.title = `SMTP: ${st.email.host}:${st.email.port} → ${rcpts} (冷却 ${st.cooldown})`;
        btn.classList.remove('hidden');
      } else {
        pill.textContent = '邮件未配置';
        pill.classList.remove('enabled');
        pill.title = '在服务器 /opt/server-monitor/alert.env 配置 SMTP 参数后重启服务即可启用';
        btn.classList.add('hidden');
      }
    } catch (_) {
      pill.textContent = '告警状态未知';
    }
  }

  async function sendTestAlert() {
    const btn = document.getElementById('test-mail-btn');
    if (!btn) return;
    btn.disabled = true;
    const orig = btn.textContent;
    btn.textContent = '发送中...';
    try {
      const resp = await fetch('/api/alerts/test', {
        method: 'POST',
        credentials: 'same-origin',
      });
      const data = await resp.json().catch(() => ({}));
      if (resp.ok && data.ok) {
        showToast('测试邮件已发送，请查收邮箱（含垃圾箱）', 'ok');
      } else {
        showToast(`发送失败：${data.error || resp.statusText}`, 'err');
      }
    } catch (e) {
      showToast(`发送失败：${e.message || '网络异常'}`, 'err');
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  }

  function bindEvents() {
    document.querySelectorAll('.range-btn').forEach(btn => {
      btn.addEventListener('click', () => {
        document.querySelectorAll('.range-btn').forEach(b => b.classList.remove('active'));
        btn.classList.add('active');
        state.range = btn.dataset.range;
        loadHistory(state.range);
      });
    });

    document.querySelectorAll('.sort-btn').forEach(btn => {
      btn.addEventListener('click', () => {
        document.querySelectorAll('.sort-btn').forEach(b => b.classList.remove('active'));
        btn.classList.add('active');
        state.procSort = btn.dataset.sort;
        if (state.snapshot) renderProcesses(state.snapshot.processes || []);
      });
    });

    document.getElementById('proc-filter').addEventListener('input', (e) => {
      state.procFilter = e.target.value;
      if (state.snapshot) renderProcesses(state.snapshot.processes || []);
    });

    const pauseBtn = document.getElementById('pause-btn');
    pauseBtn.addEventListener('click', () => {
      state.paused = !state.paused;
      pauseBtn.textContent = state.paused ? '恢复' : '暂停';
      pauseBtn.classList.toggle('paused', state.paused);
      setLiveStatus(true, state.paused ? '已暂停' : '实时');
    });

    const testBtn = document.getElementById('test-mail-btn');
    if (testBtn) {
      testBtn.addEventListener('click', () => sendTestAlert());
    }

    const logoutBtn = document.getElementById('logout-btn');
    if (logoutBtn) {
      logoutBtn.addEventListener('click', async () => {
        await fetch('/api/auth/logout', { method: 'POST', credentials: 'same-origin' }).catch(() => {});
        showAuthOverlay();
      });
    }

    const authForm = document.getElementById('auth-form');
    if (authForm) {
      authForm.addEventListener('submit', async (e) => {
        e.preventDefault();
        const input = document.getElementById('api-key-input');
        const errEl = document.getElementById('auth-error');
        const btn = document.getElementById('auth-submit');
        errEl.classList.add('hidden');
        btn.disabled = true;
        btn.textContent = '验证中...';
        try {
          const resp = await fetch('/api/auth/login', {
            method: 'POST',
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ apiKey: input.value.trim() }),
          });
          const data = await resp.json().catch(() => ({}));
          if (resp.ok && data.ok) {
            input.value = '';
            startDashboard();
          } else {
            errEl.textContent = data.error || '验证失败，请重试';
            errEl.classList.remove('hidden');
          }
        } catch (_) {
          errEl.textContent = '网络异常，请重试';
          errEl.classList.remove('hidden');
        } finally {
          btn.disabled = false;
          btn.textContent = '解锁';
        }
      });
    }

    window.addEventListener('resize', () => redrawCharts());

    // Refresh long-range history periodically
    setInterval(() => {
      if (state.started && !state.paused && state.range !== '15m' && state.range !== '1h') {
        loadHistory(state.range);
      }
    }, 30000);
  }

  function disconnectStreams() {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
    stopFallbackPolling();
    state.started = false;
  }

  function showAuthOverlay() {
    disconnectStreams();
    setLiveStatus(false, '未解锁');
    const overlay = document.getElementById('auth-overlay');
    const input = document.getElementById('api-key-input');
    const logoutBtn = document.getElementById('logout-btn');
    if (overlay) overlay.classList.remove('hidden');
    if (logoutBtn) logoutBtn.classList.add('hidden');
    if (input) setTimeout(() => input.focus(), 50);
  }

  function startDashboard() {
    const overlay = document.getElementById('auth-overlay');
    const logoutBtn = document.getElementById('logout-btn');
    if (overlay) overlay.classList.add('hidden');
    if (logoutBtn) logoutBtn.classList.toggle('hidden', !state.authRequired);
    state.started = true;
    loadAlertStatus();
    loadHistory(state.range);
    connectSSE();
  }

  async function bootstrap() {
    initCharts();
    bindEvents();

    // Auto-unlock via ?key= or ?api_key= query param, then strip from URL bar
    const params = new URLSearchParams(window.location.search);
    const urlKey = params.get('key') || params.get('api_key');
    if (urlKey) {
      await fetch('/api/auth/login', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ apiKey: urlKey.trim() }),
      }).catch(() => {});
      window.history.replaceState({}, '', window.location.pathname);
    }

    try {
      const resp = await fetch('/api/auth/status', { credentials: 'same-origin' });
      const st = await resp.json();
      state.authRequired = Boolean(st.authRequired);
      if (st.authRequired && !st.authenticated) {
        showAuthOverlay();
        return;
      }
    } catch (_) {
      // fall through and try loading
    }
    startDashboard();
  }

  bootstrap();
})();
