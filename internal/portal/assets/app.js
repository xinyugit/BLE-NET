/* W102D 设备管理页面逻辑（纯原生实现，不依赖第三方库） */
(function () {
  var state = { networks: [], selected: "", authed: false };

  function $(id) { return document.getElementById(id); }

  function api(url, data) {
    var opt = { method: data ? "POST" : "GET", headers: {}, credentials: "same-origin" };
    if (data) {
      opt.headers["Content-Type"] = "application/json";
      opt.body = JSON.stringify(data);
    }
    return fetch(url, opt).then(function (r) {
      return r.text().then(function (t) {
        var d = {};
        try { d = t ? JSON.parse(t) : {}; } catch (e) { d = {}; }
        if (r.status === 401) {
          d.ok = false;
          d.auth = false;
          showLogin();
        }
        return d;
      });
    });
  }

  function escapeHtml(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c];
    });
  }

  /* ---------- 轻提示 ---------- */
  var toastTimer = null;
  function toast(msg) {
    var el = $("toast");
    el.textContent = msg;
    el.classList.add("show");
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { el.classList.remove("show"); }, 2200);
  }

  /* ---------- 确认框 ---------- */
  var dialogOk = null;
  function confirmDialog(title, text, onOk) {
    $("dialogTitle").textContent = title;
    $("dialogText").textContent = text;
    dialogOk = onOk;
    $("dialog").classList.add("show");
  }
  function closeDialog() {
    $("dialog").classList.remove("show");
    dialogOk = null;
  }
  $("dialogCancel").addEventListener("click", closeDialog);
  $("dialogOk").addEventListener("click", function () {
    var fn = dialogOk;
    closeDialog();
    if (fn) fn();
  });

  /* ---------- 遮罩 ---------- */
  function showMask(title, text) {
    $("maskTitle").textContent = title;
    $("maskText").textContent = text;
    $("maskIP").textContent = "";
    $("maskHint").textContent = "";
    $("mask").classList.add("show");
  }
  function hideMask() { $("mask").classList.remove("show"); }

  /* ---------- 登录态 ---------- */
  function showLogin() {
    state.authed = false;
    hideMask();
    $("main").classList.add("hidden");
    $("btnLogout").classList.add("hidden");
    $("loginCard").classList.remove("hidden");
    $("loginPwd").focus();
  }

  function enter(defaultPassword) {
    state.authed = true;
    $("loginCard").classList.add("hidden");
    $("main").classList.remove("hidden");
    $("btnLogout").classList.remove("hidden");
    if (defaultPassword) toast("当前使用默认密码，建议尽快修改");
    loadSystem();
    loadStatus();
    loadScan();
  }

  function checkSession() {
    api("/api/session").then(function (d) {
      if (d.ok && d.authed) {
        enter(!!d.default_password);
      } else {
        showLogin();
      }
    }).catch(function () { showLogin(); });
  }

  function doLogin() {
    var pw = $("loginPwd").value;
    var err = $("loginErr");
    if (!pw) { err.textContent = "请输入管理密码"; return; }
    var btn = $("btnLogin");
    btn.disabled = true;
    btn.textContent = "验证中…";
    api("/api/login", { password: pw }).then(function (d) {
      btn.disabled = false;
      btn.textContent = "进入管理页面";
      if (!d.ok) { err.textContent = d.error || "登录失败"; return; }
      err.textContent = "";
      $("loginPwd").value = "";
      enter(!!d.default_password);
    }).catch(function () {
      btn.disabled = false;
      btn.textContent = "进入管理页面";
      err.textContent = "网络异常，请重试";
    });
  }

  function doLogout() {
    api("/api/logout", {}).then(function () {
      state.networks = [];
      state.selected = "";
      $("psk").value = "";
      showLogin();
    }).catch(function () { showLogin(); });
  }

  function changePassword() {
    var oldPwd = $("oldPwd").value;
    var newPwd = $("newPwd").value;
    var newPwd2 = $("newPwd2").value;
    if (!oldPwd) { toast("请输入当前密码"); return; }
    if (newPwd.length < 6 || newPwd.length > 64) { toast("新密码长度需为 6-64 位"); return; }
    if (newPwd !== newPwd2) { toast("两次输入的新密码不一致"); return; }
    var btn = $("btnChangePwd");
    btn.disabled = true;
    btn.textContent = "保存中…";
    api("/api/password", { old: oldPwd, new: newPwd }).then(function (d) {
      btn.disabled = false;
      btn.textContent = "保存新密码";
      if (!d.ok) { toast(d.error || "修改失败"); return; }
      $("oldPwd").value = "";
      $("newPwd").value = "";
      $("newPwd2").value = "";
      toast("管理密码已更新");
    }).catch(function () {
      btn.disabled = false;
      btn.textContent = "保存新密码";
      toast("网络异常，请重试");
    });
  }

  /* ---------- 设备信息 ---------- */
  function renderDevice(d) {
    var rows = [
      ["主机名", d.hostname],
      ["型号", d.model],
      ["服务版本", d.version],
      ["系统", d.os],
      ["内核", d.kernel],
      ["运行时间", d.uptime],
      ["负载", d.load],
      ["内存", d.mem_used_mb + " / " + d.mem_total_mb + " MB（" + d.mem_percent + "%）"],
      ["温度", d.temp_c > 0 ? d.temp_c.toFixed(1) + " °C" : "-"]
    ];
    var html = "";
    rows.forEach(function (r) {
      html += '<div class="row"><span class="k">' + r[0] + '</span><span class="v">' +
        escapeHtml(r[1] == null || r[1] === "" ? "-" : r[1]) + "</span></div>";
    });
    $("devInfo").innerHTML = html;
  }

  function renderIfaces(list) {
    var box = $("ifaceList");
    if (!list || !list.length) {
      box.innerHTML = '<div class="empty">没有可显示的接口</div>';
      return;
    }
    var html = "";
    list.forEach(function (it) {
      var up = it.state === "UP";
      var ip = it.ipv4 || "未分配地址";
      html += '<div class="iface">' +
        '<span class="name">' + escapeHtml(it.name) + '</span>' +
        '<span class="ip' + (it.ipv4 ? "" : " none") + '">' + escapeHtml(ip) + '</span>' +
        (it.note ? '<span class="note">' + escapeHtml(it.note) + '</span>' : "") +
        '<span class="badge' + (up ? " up" : "") + '">' + escapeHtml(it.state) + '</span>' +
        '</div>';
    });
    box.innerHTML = html;
  }

  function loadSystem() {
    if (!state.authed) return;
    api("/api/system").then(function (d) {
      if (!d.ok) return;
      renderDevice(d.device || {});
      renderIfaces((d.device || {}).interfaces || []);
    }).catch(function () {});
  }

  /* ---------- 状态 / 扫描 ---------- */
  function loadStatus() {
    if (!state.authed) return;
    api("/api/status").then(function (d) {
      if (d.ok) {
        $("curWifi").textContent = d.wifi || "未连接";
      }
    }).catch(function () { $("curWifi").textContent = "读取失败"; });
  }

  function signalText(v) {
    if (v >= 70) return "信号强";
    if (v >= 45) return "信号中";
    return "信号弱";
  }

  function renderList() {
    var box = $("netList");
    if (!state.networks.length) {
      box.innerHTML = '<div class="empty">未扫描到 WiFi，请点「重新扫描」</div>';
      return;
    }
    var html = "";
    state.networks.forEach(function (n) {
      var active = n.ssid === state.selected ? " active" : "";
      var open = (n.security === "--" || n.security === "");
      html += '<div class="net-item' + active + '" data-ssid="' + escapeHtml(n.ssid) + '">' +
        '<div><div class="name">' + escapeHtml(n.ssid) + '</div>' +
        '<div class="meta">' + signalText(n.signal) + ' · ' + (open ? "开放网络" : "加密") + '</div></div>' +
        (active ? '<span class="flag">已选</span>' : '') +
        '</div>';
    });
    box.innerHTML = html;
    Array.prototype.forEach.call(box.querySelectorAll(".net-item"), function (el) {
      el.addEventListener("click", function () {
        state.selected = el.getAttribute("data-ssid");
        renderList();
      });
    });
  }

  function loadScan() {
    if (!state.authed) return;
    $("netList").innerHTML = '<div class="empty">正在扫描…</div>';
    api("/api/scan").then(function (d) {
      if (!d.ok) {
        $("netList").innerHTML = '<div class="empty">' + escapeHtml(d.error || "扫描失败") + "</div>";
        return;
      }
      state.networks = d.networks || [];
      state.networks.sort(function (a, b) { return b.signal - a.signal; });
      renderList();
    }).catch(function () {
      $("netList").innerHTML = '<div class="empty">扫描请求失败，请重试</div>';
    });
  }

  /* ---------- 保存 WiFi ---------- */
  function save() {
    if (!state.selected) {
      toast("请先选择要连接的 WiFi");
      return;
    }
    var psk = $("psk").value;
    if (psk && (psk.length < 8 || psk.length > 63)) {
      toast("密码长度需为 8-63 位");
      return;
    }
    var btn = $("btnSave");
    btn.disabled = true;
    btn.textContent = "连接中…";
    showMask("正在连接", "设备正在连接 " + state.selected + "，请稍候…");
    api("/api/save", { ssid: state.selected, psk: psk }).then(function (d) {
      if (!d.ok) {
        hideMask();
        btn.disabled = false;
        btn.textContent = "保存并连接";
        toast(d.error || "连接失败，请重试");
        return;
      }
      showMask("连接成功", "已连接到 " + (d.ssid || state.selected));
      $("maskIP").textContent = d.ip ? "当前 IP：" + d.ip : "IP 获取中，可稍后在路由器查看";
      $("maskHint").textContent = "本页仍可访问，可继续查看状态或修改配置";
      setTimeout(function () {
        hideMask();
        btn.disabled = false;
        btn.textContent = "保存并连接";
        loadStatus();
        loadSystem();
      }, 2600);
    }).catch(function () {
      hideMask();
      btn.disabled = false;
      btn.textContent = "保存并连接";
      toast("网络异常，请重试");
    });
  }

  /* ---------- 重启 / 关机 ---------- */
  function doReboot() {
    confirmDialog("重启设备", "设备将立即重启，所有连接会中断。确定继续？", function () {
      api("/api/reboot", {}).then(function (d) {
        if (d.ok) {
          showMask("正在重启", "设备正在重启，请稍候…");
          $("maskHint").textContent = "重启后请重新连接设备蓝牙或使用 w102d.local 访问";
        } else {
          toast("重启请求失败");
        }
      }).catch(function () { toast("网络异常，请重试"); });
    });
  }

  function doPowerOff() {
    confirmDialog("关闭设备", "设备将立即关机，需手动重新上电。确定继续？", function () {
      api("/api/poweroff", {}).then(function (d) {
        if (d.ok) {
          showMask("正在关机", "设备正在关机，请稍候…");
          $("maskHint").textContent = "设备已断电，需手动重新上电";
        } else {
          toast("关机请求失败");
        }
      }).catch(function () { toast("网络异常，请重试"); });
    });
  }

  /* ---------- 事件绑定 ---------- */
  $("btnLogin").addEventListener("click", doLogin);
  $("loginPwd").addEventListener("keydown", function (e) {
    if (e.key === "Enter") doLogin();
  });
  $("btnLogout").addEventListener("click", doLogout);
  $("btnChangePwd").addEventListener("click", changePassword);
  $("btnScan").addEventListener("click", loadScan);
  $("btnRefresh").addEventListener("click", loadSystem);
  $("btnSave").addEventListener("click", save);
  $("btnReboot").addEventListener("click", doReboot);
  $("btnPowerOff").addEventListener("click", doPowerOff);

  /* ---------- 初始化 ---------- */
  checkSession();
  setInterval(function () { if (state.authed) loadSystem(); }, 10000);
})();
