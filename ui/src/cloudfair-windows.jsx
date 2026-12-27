import React, { useCallback, useEffect, useState } from "react";
import { api } from "./api";

const phaseText = {
  absent: "未安装",
  downloading: "正在下载 Windows 11 镜像",
  installing: "正在安装 Windows",
  stopped: "已停止",
  starting: "正在启动",
  running: "运行中",
  failed: "出错了",
};

// Cloud Fair: the Windows 11 guest next to the Debian environment.
export function CloudFairWindows() {
  const [view, setView] = useState(null);
  const [error, setError] = useState("");
  const load = useCallback(async () => {
    try { setView(await api("/windows-guest")); } catch (e) { setError(e.message); }
  }, []);
  useEffect(() => { load(); }, [load]);
  const phase = view?.status?.phase;
  useEffect(() => {
    if (!["downloading", "installing", "starting"].includes(phase)) return;
    const timer = setInterval(load, 3000);
    return () => clearInterval(timer);
  }, [phase, load]);
  const act = async (action) => {
    setError("");
    try { await api("/windows-guest/" + action, {}); setTimeout(load, 500); } catch (e) { setError(e.message); }
  };
  if (!view) return null;
  const s = view.status;
  return <section className="cloudfair-login" aria-label="Windows 虚拟机">
    <h3>Windows 虚拟机（测试版）</h3>
    {view.unsupported ? <p className="footnote">{view.unsupported}</p> : <>
      <p>状态：{phaseText[s.phase] || s.phase}{s.phase === "downloading" && s.progress ? `（${s.progress}%）` : ""}</p>
      {s.message && s.phase !== "running" && <p className="footnote">{s.message}</p>}
      {s.phase === "absent" && <>
        <p className="footnote">将从微软官网下载 Windows 11 企业版评估镜像（约 6 GB，可免费试用 90 天，之后需要您自己的 Windows 授权），自动安装到独立的虚拟机中，约需 30–60 分钟。需要至少 8 GB 内存和 64 GB 可用硬盘空间。</p>
        <button className="primary" onClick={() => act("install")}>安装 Windows 虚拟机</button>
      </>}
      {s.phase === "stopped" && <button className="primary" onClick={() => act("start")}>启动</button>}
      {s.phase === "running" && <button onClick={() => act("stop")}>停止</button>}
      {s.phase === "failed" && <button onClick={() => act(view.status.installed ? "start" : "install")}>重试</button>}
    </>}
    {(error || s.error) && <p className="error-message">{error || s.error}</p>}
  </section>;
}
