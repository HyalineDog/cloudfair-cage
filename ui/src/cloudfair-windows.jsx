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
  const [own, setOwn] = useState(false);
  const [iso, setIso] = useState("");
  const [key, setKey] = useState("");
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
  const act = async (action, body = {}) => {
    setError("");
    try { await api("/windows-guest/" + action, body); setTimeout(load, 500); } catch (e) { setError(e.message); }
  };
  const install = () => act("install", own ? { iso, product_key: key } : {});
  const lic = view?.license;
  const [share, setShare] = useState(null);
  const shareValue = share ?? view?.share ?? "";
  if (!view) return null;
  const s = view.status;
  return <section className="cloudfair-login" aria-label="Windows 虚拟机">
    <h3>Windows 虚拟机（测试版）</h3>
    {view.unsupported ? <p className="footnote">{view.unsupported}</p> : <>
      <p>状态：{phaseText[s.phase] || s.phase}{s.phase === "downloading" && s.progress ? `（${s.progress}%）` : ""}</p>
      {s.message && s.phase !== "running" && <p className="footnote">{s.message}</p>}
      {s.phase === "absent" && <>
        <p className="footnote">自动安装到独立的虚拟机中，约需 30–60 分钟，需要至少 8 GB 内存和 64 GB 可用硬盘空间。虚拟机没有自己的网络，全部流量只能经您账号的 Cloud Fair 线路出去。</p>
        <label><input type="radio" checked={!own} onChange={() => setOwn(false)} /> 免费试用：从微软官网下载 Windows 11 企业版评估镜像（约 6 GB，可用 90 天）</label>
        <label><input type="radio" checked={own} onChange={() => setOwn(true)} /> 使用我自己的 Windows 11 授权</label>
        {own && <>
          <p className="footnote">评估版到期后不能输入密钥转正，需要用您自己的安装镜像重新安装。请从微软官网下载 Windows 11 镜像（.iso），填写它在本机的完整路径和产品密钥。</p>
          <input placeholder="例如 C:\Users\me\Downloads\Win11.iso" value={iso} onChange={(e) => setIso(e.target.value)} />
          <input placeholder="产品密钥 XXXXX-XXXXX-XXXXX-XXXXX-XXXXX" value={key} onChange={(e) => setKey(e.target.value)} />
        </>}
        <button className="primary" disabled={own && (!iso.trim() || !key.trim())} onClick={install}>安装 Windows 虚拟机</button>
      </>}
      {s.phase === "stopped" && <>
        <button className="primary" onClick={() => act("start")}>启动</button>
        <button onClick={() => { if (window.confirm("删除 Windows 虚拟机？虚拟机里的所有文件都会被删除，无法恢复。")) act("remove"); }}>删除虚拟机</button>
      </>}
      {s.phase === "running" && lic && (lic.evaluation
        ? <p className={lic.days_left <= 14 ? "error-message" : "footnote"}>Windows 评估版还剩 {lic.days_left} 天。到期后需要删除这个虚拟机，再用您自己的 Windows 11 镜像和授权重新安装。</p>
        : !lic.activated && <p className="error-message">Windows 尚未激活{lic.days_left ? `，还剩 ${lic.days_left} 天` : ""}。</p>)}
      {(s.phase === "running" || s.phase === "stopped") && <div>
        <p className="footnote">共享文件夹：电脑上的这个文件夹会出现在 Windows 虚拟机的 Z: 盘，PowerShell 打开时自动进入。</p>
        <input placeholder="电脑上文件夹的完整路径，留空表示不共享" value={shareValue} onChange={(e) => setShare(e.target.value)} />
        <button onClick={() => act("share", { dir: shareValue })}>保存共享文件夹</button>
      </div>}
      {s.phase === "running" && <>
        <button className="primary" onClick={() => act("terminal")}>打开 PowerShell（输入 claude 启动 Claude Code）</button>
        <button onClick={() => act("stop")}>停止</button>
      </>}
      {s.phase === "failed" && <button onClick={() => act(view.status.installed ? "start" : "install")}>重试</button>}
    </>}
    {(error || s.error) && <p className="error-message">{error || s.error}</p>}
  </section>;
}
