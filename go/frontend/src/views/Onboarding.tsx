import { useState } from "react";
import { Button } from "xwang-ui";
import { call } from "../api";
import { useFeedback } from "../feedback";
import { Icon } from "../components/shell";
import libraryArt from "../../assets/library.svg";

export function Onboarding({
  libraryId,
  addLibrary,
  done,
}: {
  libraryId: string;
  addLibrary: () => Promise<void>;
  done: () => void;
}) {
  const [step, setStep] = useState(0);
  const [busy, setBusy] = useState(false);
  const { run } = useFeedback();
  const steps = [
    [
      "添加视频库",
      "选择存放影片的根目录。请将视频放在对应的演员文件夹中。",
      "添加第一个视频库",
    ],
    [
      "配置刮削器",
      "选择用于获取封面和影片资料的刮削器。部分站点需要本机安装 Chrome。",
      "选择刮削器",
    ],
    [
      "扫描并开始",
      "扫描视频库并建立本地索引。之后可以在「扫描与待处理」选择要补充资料的影片。",
      "立即扫描入库",
    ],
  ];
  function finish() {
    localStorage.setItem("cinevault.onboarded", "1");
    done();
  }
  async function next() {
    setBusy(true);
    await run("引导操作失败", async () => {
      if (step === 0) {
        await addLibrary();
        return;
      }
      if (step === 1) {
        const path = await call("PickExecutable", "选择刮削器");
        if (!path) return;
        const cfg = await call("GetConfig");
        await call("SaveConfig", { ...cfg, scraperPath: path });
        setStep(2);
        return;
      }
      if (libraryId) await call("ImportLibrary", libraryId);
      finish();
    });
    setBusy(false);
  }
  const added = step === 0 && !!libraryId;
  return (
    <div className="page onboard">
      <div className="page-body">
        <section className="welcome">
          <ol aria-label="首次引导">
            {steps.map(([label], i) => (
              <li key={label} aria-current={step === i ? "step" : undefined}>
                <span>{i + 1}</span>
                {label}
              </li>
            ))}
          </ol>
          <img src={libraryArt} alt="" width="340" />
          <h1>
            {added
              ? "已添加视频库"
              : step === 0
                ? "欢迎使用视频库"
                : steps[step][0]}
          </h1>
          <p>
            {added ? "继续配置刮削器，或再添加一个视频库。" : steps[step][1]}
          </p>
          {step === 0 && !added && <code>视频库 / 演员名 / 视频文件.mp4</code>}
          <div className="empty-actions">
            {step > 0 && (
              <Button
                variant="secondary"
                disabled={busy}
                onClick={() => setStep((n) => n - 1)}
              >
                上一步
              </Button>
            )}
            <Button
              size="lg"
              variant={added ? "secondary" : "default"}
              disabled={busy}
              onClick={() => void next()}
            >
              {step === 0 && <Icon name="folder_special" />}
              {added ? "再添加一个库" : steps[step][2]}
            </Button>
            {added && (
              <Button size="lg" disabled={busy} onClick={() => setStep(1)}>
                下一步
              </Button>
            )}
          </div>
          <Button
            variant="ghost"
            disabled={busy}
            onClick={() => (step === 1 ? setStep(2) : finish())}
          >
            {step === 1
              ? "跳过，稍后配置"
              : step === 0
                ? "跳过引导"
                : "完成引导"}
          </Button>
        </section>
      </div>
    </div>
  );
}
